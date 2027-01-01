package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Copies and moves of servers (docs/decisions.md "Copies, test mirrors and
// moves"), all admin-only:
//
//   - POST /servers/{id}/clone   a new server from a copy of {id}, on any node,
//     with or without the worlds and plugins, marked as a test copy of {id}
//   - POST /servers/{id}/refresh the test copy {id} takes the main server's
//     files again (everything, or only configs and plugins), optionally with
//     the players anonymised; never the other way round
//   - POST /servers/{id}/move    {id} goes to another node
//
// Each runs as a job on the panel, detached from the request (a closed tab
// does not stop it), while the servers it touches are locked like a backup
// (backup.Service.TryLock): one task per server. GET /servers/{id}/transfer
// shows the steps with their progress. A body with "dry_run": true only
// checks and answers what would happen. The machinery is in transfercopy.go.

// transferJobs keeps the running (and last) job of each server.
type transferJobs struct {
	mu   sync.Mutex
	jobs map[string]*transferJob // job's server id
}

func newTransferJobs() *transferJobs { return &transferJobs{jobs: map[string]*transferJob{}} }

func (t *transferJobs) get(id string) *transferJob {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.jobs[id]
}

func (t *transferJobs) put(id string, j *transferJob) {
	t.mu.Lock()
	t.jobs[id] = j
	t.mu.Unlock()
}

// transferStep is one step of a job; Progress is set while it runs, where
// the bytes are known.
type transferStep struct {
	ID       string             `json:"id"`
	Label    string             `json:"label"`
	Status   string             `json:"status"` // pending, active, done, failed, skipped
	Detail   string             `json:"detail,omitempty"`
	Progress *progress.Progress `json:"progress,omitempty"`
}

// transferReport is what a job stores with its record (report column).
type transferReport struct {
	Steps    []transferStep `json:"steps"`
	Warnings []string       `json:"warnings"`
	// Result says what happened, for the person who started it.
	Result string `json:"result,omitempty"`
}

type transferJob struct {
	mu  sync.Mutex
	rec *store.ServerTransfer
	rep transferReport
}

func newTransferJob(rec *store.ServerTransfer, steps ...transferStep) *transferJob {
	for k := range steps {
		if steps[k].Status == "" {
			steps[k].Status = "pending"
		}
	}
	return &transferJob{rec: rec, rep: transferReport{Steps: steps, Warnings: []string{}}}
}

func (j *transferJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.rec.Status == store.TransferRunning
}

func (j *transferJob) set(id, status, detail string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for k := range j.rep.Steps {
		if j.rep.Steps[k].ID == id && j.rep.Steps[k].Status != "skipped" {
			j.rep.Steps[k].Status = status
			if detail != "" || status == "active" {
				j.rep.Steps[k].Detail = detail
			}
			if status != "active" {
				j.rep.Steps[k].Progress = nil
			}
		}
	}
}

func (j *transferJob) skip(id, detail string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for k := range j.rep.Steps {
		if j.rep.Steps[k].ID == id {
			j.rep.Steps[k].Status, j.rep.Steps[k].Detail = "skipped", detail
		}
	}
}

// reporter shows progress on step id.
func (j *transferJob) reporter(id string) progress.Func {
	return func(p progress.Progress) {
		j.mu.Lock()
		defer j.mu.Unlock()
		for k := range j.rep.Steps {
			if j.rep.Steps[k].ID == id && j.rep.Steps[k].Status == "active" {
				j.rep.Steps[k].Progress = &p
			}
		}
	}
}

func (j *transferJob) warn(w ...string) {
	j.mu.Lock()
	j.rep.Warnings = append(j.rep.Warnings, w...)
	j.mu.Unlock()
}

// end marks the job done or failed (msg) and closes its open steps.
func (j *transferJob) end(msg, result string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if msg == "" {
		j.rec.Status = store.TransferDone
	} else {
		j.rec.Status, j.rec.Error = store.TransferFailed, msg
	}
	j.rep.Result = result
	for k := range j.rep.Steps {
		switch j.rep.Steps[k].Status {
		case "active":
			j.rep.Steps[k].Status = "failed"
		case "pending":
			j.rep.Steps[k].Status = "skipped"
		}
		j.rep.Steps[k].Progress = nil
	}
}

func (j *transferJob) view() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec := *j.rec
	rep := j.rep
	rep.Steps = slices.Clone(rep.Steps)
	rep.Warnings = slices.Clone(rep.Warnings)
	var opts map[string]any
	_ = json.Unmarshal([]byte(rec.Options), &opts)
	return map[string]any{"transfer": rec, "options": opts, "report": rep, "running": rec.Status == store.TransferRunning}
}

func (s *Server) saveTransfer(j *transferJob) {
	j.mu.Lock()
	b, _ := json.Marshal(j.rep)
	j.rec.Report = string(b)
	rec := *j.rec
	j.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.store.UpdateTransfer(ctx, &rec); err != nil {
		s.log.Warn("store transfer", "server", rec.ServerID, "err", err)
	}
}

// GET /servers/{id}/transfer: the running or last copy job of the server.
func (s *Server) transferStatus(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if j := s.xfer.get(v.ID); j != nil {
		writeJSON(w, http.StatusOK, j.view())
		return
	}
	rec, err := s.store.LatestTransfer(r.Context(), v.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"transfer": nil, "running": false})
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	j := &transferJob{rec: rec}
	_ = json.Unmarshal([]byte(rec.Report), &j.rep)
	writeJSON(w, http.StatusOK, j.view())
}

// RecoverTransfers marks jobs that were running when the panel stopped as
// failed. A move had not switched the server's node yet (that is its last
// step, one database update), so the server is on its old node; a clone's
// new server is marked failed; a refresh may have left the test copy half
// refreshed.
func (s *Server) RecoverTransfers(ctx context.Context) {
	list, err := s.store.RunningTransfers(ctx)
	if err != nil {
		s.log.Warn("recover transfers", "err", err)
		return
	}
	for _, t := range list {
		switch t.Kind {
		case store.TransferClone:
			t.Error = "The panel stopped while the copy was made. Delete this server and clone again."
			if v, err := s.store.Server(ctx, t.ServerID); err == nil && v.InstallState != store.InstallInstalled {
				_ = s.store.SetInstallResult(ctx, v.ID, store.InstallFailed, t.Error, v.MCVersion, v.Build, v.JavaMajor, v.Launch)
			}
		case store.TransferMove:
			t.Error = "The panel stopped during the move. The server stayed on its old node; start it again there. Files copied to the new node may be left in its servers and backups folders."
		default:
			t.Error = "The panel stopped during the refresh. The test copy may be half refreshed; refresh it again."
		}
		t.Status = store.TransferFailed
		if err := s.store.UpdateTransfer(ctx, t); err != nil {
			s.log.Warn("recover transfer", "id", t.ID, "err", err)
		}
	}
}

// ---- shared checks ----

// copyBusy says why a server cannot take part in a copy now ("" = it can).
func (s *Server) copyBusy(v *store.Server, rt nodes.Runtime) string {
	if j := s.xfer.get(v.ID); j != nil && j.running() {
		return v.Name + ": a copy or move is already running for this server."
	}
	if r := s.busyReason(v, rt); r != "" {
		return v.Name + ": " + r
	}
	return ""
}

// targetNode loads the node a copy goes to and checks it can run v there.
func (s *Server) targetNode(ctx context.Context, nodeID string, v *store.Server) (*store.Node, nodes.Runtime, int, string) {
	n, err := s.store.Node(ctx, nodeID)
	if err != nil {
		return nil, nil, http.StatusUnprocessableEntity, "Pick a node."
	}
	rt := s.nodes.For(n.ID)
	if rt == nil {
		return nil, nil, http.StatusConflict, "The node " + n.Name + " has no runtime. Turn on the local node or install the agent on it."
	}
	if !s.nodes.IsLocal(n.ID) {
		if !s.nodeOnline(n.ID) {
			return nil, nil, http.StatusConflict, "The node " + n.Name + " is offline: its agent is not connected."
		}
	}
	if v.Runtime == "docker" && !rt.HasDocker() {
		return nil, nil, http.StatusConflict, "The server runs in Docker, which is not available on " + n.Name + ". Install Docker there, or switch the server to native Java first."
	}
	if v.Runtime == "native" && v.JavaMajor > 0 {
		if p := s.nodeJavaProblem(ctx, n.ID, v.JavaMajor); p != "" {
			return nil, nil, http.StatusConflict, p
		}
	}
	return n, rt, 0, ""
}

// copySpace refuses a copy the target disk cannot hold: the archive arrives
// there and is unpacked next to it (plus the source's archive when both are
// on one disk, and extra bytes such as backups being moved).
func (s *Server) copySpace(ctx context.Context, srcRT nodes.Runtime, srcID string, dstRT nodes.Runtime, sameDisk bool, extra int64) string {
	ssn, ok1 := srcRT.(backup.SpaceNode)
	dsn, ok2 := dstRT.(backup.SpaceNode)
	if !ok1 || !ok2 {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	size, err := ssn.ServerSize(ctx, srcID)
	if err != nil {
		return "" // unknown: go ahead, a full disk fails the copy before the swap
	}
	free, err := dsn.FreeSpace(ctx)
	if err != nil {
		return ""
	}
	need := 2*size + extra
	if sameDisk {
		need += size
	}
	if err := backupfs.CheckSpace("the copy", dsn.DiskName(), need, free, "the server folder is "+backupfs.HumanBytes(size)); err != nil {
		return capitalize(err.Error())
	}
	return ""
}

// transferPlan is what a dry run answers.
type transferPlan struct {
	NodeName string   `json:"node_name"`
	Port     int      `json:"port"`
	PortNote string   `json:"port_note,omitempty"`
	Warnings []string `json:"warnings"`
}

func (s *Server) startTransfer(w http.ResponseWriter, r *http.Request, rec *store.ServerTransfer, j *transferJob, opts any) bool {
	b, _ := json.Marshal(opts)
	rec.Options = string(b)
	rec.CreatedBy = userFrom(r).ID
	rec.Status = store.TransferRunning
	if err := s.store.CreateTransfer(r.Context(), rec); err != nil {
		s.internal(w, r, err)
		return false
	}
	s.xfer.put(rec.ServerID, j)
	return true
}

// finishTransfer stores, audits, notes and notifies the end of a job.
func (s *Server) finishTransfer(j *transferJob, by, action, serverID string, rt nodes.Runtime, what string) {
	s.saveTransfer(j)
	j.mu.Lock()
	status, msg, result := j.rec.Status, j.rec.Error, j.rep.Result
	j.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if status == store.TransferDone {
		s.store.Audit(ctx, by, action+".done", serverID, result)
		if rt != nil {
			rt.Note(serverID, "%s", result)
		}
		s.notifyBus.Publish(notify.Event{Type: notify.CopyDone, ServerID: serverID, Subject: what, Message: result})
		return
	}
	s.store.Audit(ctx, by, action+".failed", serverID, msg)
	if rt != nil {
		rt.Note(serverID, "\x1b[31m%s failed:\x1b[0m %s", what, msg)
	}
	s.notifyBus.Publish(notify.Event{Type: notify.CopyFailed, ServerID: serverID, Subject: what, Message: msg})
}

// jobContext is the context a job runs on: detached from the request, so a
// closed tab or a proxy timeout cannot stop it in the middle.
func jobContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 24*time.Hour)
}

// ---- clone ----

type cloneInput struct {
	Name    string `json:"name"`
	NodeID  string `json:"node_id"`
	Worlds  bool   `json:"worlds"`
	Plugins bool   `json:"plugins"`
	// TestCopy links the copy to its source (refresh); default true
	TestCopy *bool `json:"test_copy"`
	DryRun   bool  `json:"dry_run"`
}

// POST /servers/{id}/clone
func (s *Server) cloneServer(w http.ResponseWriter, r *http.Request) {
	src := s.loadServer(w, r)
	if src == nil {
		return
	}
	srcRT := s.runtimeFor(w, src)
	if srcRT == nil || s.bk == nil {
		if srcRT != nil {
			problem(w, http.StatusConflict, "Copies need the backup service, which runs with a local node.")
		}
		return
	}
	in := cloneInput{Worlds: true, Plugins: true}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 48 {
		problem(w, http.StatusUnprocessableEntity, "Server names are 1 to 48 characters.")
		return
	}
	if in.NodeID == "" {
		in.NodeID = src.NodeID
	}
	testCopy := in.TestCopy == nil || *in.TestCopy
	ctx := r.Context()
	if msg := s.copyBusy(src, srcRT); msg != "" {
		problem(w, http.StatusConflict, msg)
		return
	}
	node, dstRT, code, msg := s.targetNode(ctx, in.NodeID, src)
	if msg != "" {
		problem(w, code, msg)
		return
	}
	if p := s.sendProblem(ctx, dstRT, node.Name); p != "" {
		problem(w, http.StatusConflict, p)
		return
	}
	plan := transferPlan{NodeName: node.Name, Warnings: []string{}}
	if s.bk.HasDatabase(ctx, src.ID) {
		if src.Runtime == "native" && node.ID == src.NodeID {
			problem(w, http.StatusConflict, src.Name+" has its own database, and a native copy on the same node could reach it with the plugin settings it copies, so the copy would write into the main server's data. Clone onto another node, or switch "+src.Name+" to Docker first.")
			return
		}
		plan.Warnings = append(plan.Warnings, "The database is not copied. Plugins that use it point to "+src.Name+"'s database, which the copy cannot reach; turn on a database for the copy and change their settings.")
	}
	if len(src.ExtraPorts) > 0 {
		plan.Warnings = append(plan.Warnings, "Extra ports are not copied; add them in the copy's settings if it needs them.")
	}
	if src.Bedrock {
		plan.Warnings = append(plan.Warnings, "Bedrock players are off on the copy; turn it on in its settings.")
	}
	if src.Hostname != "" {
		plan.Warnings = append(plan.Warnings, "The copy has no hostname; players reach it by its port until you give it one.")
	}
	if node.ID == src.NodeID {
		plan.Warnings = append(plan.Warnings, "Plugins that open their own ports (web maps, voice chat) use the same ports as "+src.Name+"; change them in the copy before both run at once.")
	}
	if !in.Worlds && src.Kind != "proxy" {
		plan.Warnings = append(plan.Warnings, "Without the worlds, the copy creates a new world on its first start.")
	}
	if !in.Plugins && src.Kind != "proxy" {
		plan.Warnings = append(plan.Warnings, "Without plugins and mods, a modded world can lose its modded blocks.")
	}
	sameDisk := node.ID == src.NodeID
	if p := s.copySpace(ctx, srcRT, src.ID, dstRT, sameDisk, 0); p != "" && in.Worlds {
		problem(w, http.StatusConflict, p)
		return
	}
	port, err := s.freePort(ctx, node.ID, s.nodes.IsLocal(node.ID))
	if err != nil {
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	plan.Port = port
	if in.DryRun {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	unlockSrc, err := s.bk.TryLock(src.ID, backup.Operation{Kind: "copy", Step: "preparing"})
	if err != nil {
		problem(w, http.StatusConflict, src.Name+": a backup, restore or other task is running; wait for it to finish.")
		return
	}
	copyOf := ""
	if testCopy {
		copyOf = src.ID
	}
	v := &store.Server{NodeID: node.ID, Name: in.Name, Port: port, InstallState: store.InstallInstalling, DiskQuotaMB: src.DiskQuotaMB}
	u := userFrom(r)
	if err := s.store.CloneServer(ctx, src.ID, v, copyOf, u.ID); err != nil {
		unlockSrc()
		s.internal(w, r, err)
		return
	}
	unlockDst, _ := s.bk.TryLock(v.ID, backup.Operation{Kind: "copy", Step: "preparing"})
	rec := &store.ServerTransfer{ServerID: v.ID, Kind: store.TransferClone, SourceID: src.ID, FromNode: src.NodeID, ToNode: node.ID}
	j := newTransferJob(rec,
		transferStep{ID: "archive", Label: "Archive " + src.Name},
		transferStep{ID: "send", Label: "Copy the archive to " + node.Name},
		transferStep{ID: "unpack", Label: "Unpack the files"},
		transferStep{ID: "finish", Label: "Set up the copy"},
	)
	j.warn(plan.Warnings...)
	opts := map[string]any{"worlds": in.Worlds, "plugins": in.Plugins, "test_copy": testCopy, "name": in.Name}
	if !s.startTransfer(w, r, rec, j, opts) {
		unlockSrc()
		unlockDst()
		return
	}
	s.proxyChanged()
	s.store.Audit(ctx, u.ID, "server.clone", v.ID, fmt.Sprintf("from %s (%s) to node %s, worlds=%t plugins=%t test_copy=%t", src.Name, src.ID, node.Name, in.Worlds, in.Plugins, testCopy))
	go func() {
		defer unlockDst()
		ctx, cancel := jobContext()
		defer cancel()
		s.runClone(ctx, j, src, srcRT, v, dstRT, node, in, unlockSrc)
		s.finishTransfer(j, u.ID, "server.clone", v.ID, dstRT, "Copy of "+src.Name)
	}()
	out := j.view()
	out["server"] = s.viewServerFor(r, v, map[string]string{node.ID: node.Name})
	writeJSON(w, http.StatusAccepted, out)
}

func (s *Server) runClone(ctx context.Context, j *transferJob, src *store.Server, srcRT nodes.Runtime, v *store.Server, dstRT nodes.Runtime, node *store.Node, in cloneInput, unlockSrc func()) {
	srcLocked := true
	defer func() {
		if srcLocked {
			unlockSrc()
		}
	}()
	release, err := dstRT.Hold(v.ID, "it is being copied")
	if err != nil {
		release = func() {}
	}
	var sent *sentArchive
	file := transferFile(j.rec.ID)
	fail := func(step string, err error) {
		release()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if sent != nil {
			sent.cleanup(cctx)
		}
		_ = srcRT.BackupRemove(cctx, src.ID, file)
		// the copy's folder and its registration on the node go; the record
		// stays, failed, so the error can be read on its page
		_ = dstRT.Delete(cctx, v.ID)
		_ = dstRT.BackupRemove(cctx, v.ID, "")
		msg := fmt.Sprintf("%s: %v. Delete this server and try again.", step, err)
		_ = s.store.SetInstallResult(cctx, v.ID, store.InstallFailed, "The copy failed. "+msg, v.MCVersion, v.Build, v.JavaMajor, v.Launch)
		j.end(msg, "")
	}

	j.set("archive", "active", "")
	ignore := ""
	if !in.Worlds {
		ig, names, err := s.worldIgnore(ctx, srcRT, src)
		if err != nil {
			fail("Finding the worlds", err)
			return
		}
		ignore += ig
		if len(names) > 0 {
			j.set("archive", "active", "Without "+strings.Join(names, ", "))
		}
	}
	if !in.Plugins {
		ignore += "/plugins/\n/mods/\n"
	}
	res, err := s.bk.Snapshot(ctx, backup.SnapshotRequest{Server: src, File: file, Ignore: ignore, Progress: j.reporter("archive")})
	// the source is free again: everything after works on the archive
	unlockSrc()
	srcLocked = false
	if err != nil {
		fail("Archiving "+src.Name, err)
		return
	}
	j.warn(res.Warnings...)
	j.set("archive", "done", backupfs.HumanBytes(res.Size))

	j.set("send", "active", "")
	if err := register(ctx, dstRT, v); err != nil {
		fail("Preparing the node", err)
		return
	}
	sent, err = s.sendArchive(ctx, srcRT, src.ID, file, res.Size, res.SHA256, dstRT, v.ID, j.rec.ID+".tar.zst", j.reporter("send"))
	if err != nil {
		fail("Copying the archive", err)
		return
	}
	j.set("send", "done", "")

	j.set("unpack", "active", "")
	warns, err := dstRT.BackupReplace(progress.With(ctx, j.reporter("unpack")), v.ID, sent.src)
	if err != nil {
		fail("Unpacking", err)
		return
	}
	j.warn(warns...)
	j.set("unpack", "done", "")
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	defer cancel()
	sent.cleanup(cctx)
	sent = nil
	_ = srcRT.BackupRemove(cctx, src.ID, file)

	j.set("finish", "active", "")
	if err := s.fixCopyProperties(ctx, dstRT, v, true); err != nil {
		j.warn("Could not adjust server.properties: " + err.Error())
	}
	if err := s.store.SetInstallResult(ctx, v.ID, store.InstallInstalled, "", src.MCVersion, src.Build, src.JavaMajor, src.Launch); err != nil {
		fail("Saving the copy", err)
		return
	}
	release()
	s.quota.Changed(v.ID)
	j.set("finish", "done", "")
	j.end("", fmt.Sprintf("Copied %s to %s on %s (port %d). It is stopped; start it when you are ready.", src.Name, v.Name, node.Name, v.Port))
}

// ---- refresh ----

const (
	refreshAll     = "all"
	refreshConfigs = "configs"
)

type refreshInput struct {
	Scope     string `json:"scope"`
	Anonymise bool   `json:"anonymise"`
	DryRun    bool   `json:"dry_run"`
}

// POST /servers/{id}/refresh: {id} is the test copy.
func (s *Server) refreshServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	if s.bk == nil {
		problem(w, http.StatusConflict, "Copies need the backup service, which runs with a local node.")
		return
	}
	var in refreshInput
	if !decode(w, r, &in) {
		return
	}
	if in.Scope != refreshAll && in.Scope != refreshConfigs {
		problem(w, http.StatusUnprocessableEntity, "Scope must be all or configs.")
		return
	}
	ctx := r.Context()
	// the one direction: only a test copy is ever written, from its main server
	if v.CopyOf == "" {
		problem(w, http.StatusConflict, v.Name+" is not a test copy, so nothing is copied into it. Only test copies can be refreshed, from the server they were cloned from.")
		return
	}
	src, err := s.store.Server(ctx, v.CopyOf)
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusConflict, "The server this is a test copy of was deleted.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if src.ID == v.ID {
		problem(w, http.StatusConflict, "A server cannot be refreshed from itself.")
		return
	}
	srcRT := s.nodes.For(src.NodeID)
	if srcRT == nil {
		problem(w, http.StatusConflict, src.Name+"'s node has no runtime.")
		return
	}
	for _, x := range []struct {
		v  *store.Server
		rt nodes.Runtime
	}{{v, rt}, {src, srcRT}} {
		if msg := s.copyBusy(x.v, x.rt); msg != "" {
			problem(w, http.StatusConflict, msg)
			return
		}
	}
	if !isStopped(rt, v.ID) {
		problem(w, http.StatusConflict, "Stop "+v.Name+" first: a test copy is refreshed while it is stopped.")
		return
	}
	nodeName := s.nodeNames(ctx)[v.NodeID]
	if in.Scope == refreshAll {
		if p := s.sendProblem(ctx, rt, nodeName); p != "" {
			problem(w, http.StatusConflict, p)
			return
		}
		if p := s.copySpace(ctx, srcRT, src.ID, rt, src.NodeID == v.NodeID, 0); p != "" {
			problem(w, http.StatusConflict, p)
			return
		}
	}
	plan := transferPlan{NodeName: nodeName, Port: v.Port, Warnings: []string{}}
	if s.bk.HasDatabase(ctx, src.ID) {
		if v.Runtime == "native" && v.NodeID == src.NodeID {
			problem(w, http.StatusConflict, src.Name+" has its own database, and the native test copy on the same node could reach it with the plugin settings a refresh copies. Move the test copy to another node or to Docker first.")
			return
		}
		plan.Warnings = append(plan.Warnings, "The database is not copied; plugins keep pointing to the database settings of "+src.Name+".")
	}
	if in.Scope == refreshAll {
		plan.Warnings = append(plan.Warnings, "Everything in "+v.Name+" is replaced, its world too.")
	}
	if in.DryRun {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	unlockDst, err := s.bk.TryLock(v.ID, backup.Operation{Kind: "refresh", Step: "preparing"})
	if err != nil {
		problem(w, http.StatusConflict, v.Name+": a backup, restore or other task is running; wait for it to finish.")
		return
	}
	unlockSrc, err := s.bk.TryLock(src.ID, backup.Operation{Kind: "copy", Step: "preparing"})
	if err != nil {
		unlockDst()
		problem(w, http.StatusConflict, src.Name+": a backup, restore or other task is running; wait for it to finish.")
		return
	}
	release, err := rt.Hold(v.ID, "it is being refreshed from "+src.Name)
	if err != nil {
		unlockSrc()
		unlockDst()
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	rec := &store.ServerTransfer{ServerID: v.ID, Kind: store.TransferRefresh, SourceID: src.ID, FromNode: src.NodeID, ToNode: v.NodeID}
	steps := []transferStep{
		{ID: "archive", Label: "Archive " + src.Name},
		{ID: "send", Label: "Copy the archive to " + nodeName},
		{ID: "unpack", Label: "Put the files in place"},
	}
	if in.Anonymise {
		steps = append(steps, transferStep{ID: "anonymise", Label: "Anonymise the players"})
	}
	steps = append(steps, transferStep{ID: "finish", Label: "Finish"})
	j := newTransferJob(rec, steps...)
	j.warn(plan.Warnings...)
	if !s.startTransfer(w, r, rec, j, map[string]any{"scope": in.Scope, "anonymise": in.Anonymise}) {
		release()
		unlockSrc()
		unlockDst()
		return
	}
	u := userFrom(r)
	s.store.Audit(ctx, u.ID, "server.refresh", v.ID, fmt.Sprintf("from %s (%s), scope=%s anonymise=%t", src.Name, src.ID, in.Scope, in.Anonymise))
	rt.Note(v.ID, "Refreshing from %s (%s).", src.Name, map[string]string{refreshAll: "everything", refreshConfigs: "configs and plugins"}[in.Scope])
	go func() {
		defer unlockDst()
		defer release()
		ctx, cancel := jobContext()
		defer cancel()
		s.runRefresh(ctx, j, src, srcRT, v, rt, in, unlockSrc)
		s.finishTransfer(j, u.ID, "server.refresh", v.ID, rt, "Refresh from "+src.Name)
	}()
	writeJSON(w, http.StatusAccepted, j.view())
}

func (s *Server) runRefresh(ctx context.Context, j *transferJob, src *store.Server, srcRT nodes.Runtime, v *store.Server, rt nodes.Runtime, in refreshInput, unlockSrc func()) {
	srcLocked := true
	defer func() {
		if srcLocked {
			unlockSrc()
		}
	}()
	file := transferFile(j.rec.ID)
	var sent *sentArchive
	cleanup := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if sent != nil {
			sent.cleanup(cctx)
			sent = nil
		}
		_ = srcRT.BackupRemove(cctx, src.ID, file)
	}
	defer cleanup()
	fail := func(step string, err error, changed bool) {
		msg := fmt.Sprintf("%s: %v.", step, err)
		if changed {
			msg += " The test copy may be half refreshed; refresh it again."
		} else {
			msg += " " + v.Name + " was not changed."
		}
		j.end(msg, "")
	}

	j.set("archive", "active", "")
	ignore := ""
	if in.Scope == refreshConfigs {
		top, err := listTop(ctx, srcRT, src.ID)
		if err != nil {
			fail("Listing "+src.Name, err, false)
			return
		}
		ignore = refreshIgnore(top)
	}
	res, err := s.bk.Snapshot(ctx, backup.SnapshotRequest{Server: src, File: file, Ignore: ignore, Progress: j.reporter("archive")})
	unlockSrc()
	srcLocked = false
	if err != nil {
		fail("Archiving "+src.Name, err, false)
		return
	}
	j.warn(res.Warnings...)
	j.set("archive", "done", backupfs.HumanBytes(res.Size))
	if in.Scope == refreshAll && s.quota != nil {
		if err := s.quota.CheckRestore(ctx, v, res.Unpacked, res.Size); err != nil {
			fail("The copy does not fit "+v.Name+"'s disk quota", err, false)
			return
		}
	}

	if in.Scope == refreshAll {
		j.set("send", "active", "")
		sent, err = s.sendArchive(ctx, srcRT, src.ID, file, res.Size, res.SHA256, rt, v.ID, j.rec.ID+".tar.zst", j.reporter("send"))
		if err != nil {
			fail("Copying the archive", err, false)
			return
		}
		j.set("send", "done", "")
		j.set("unpack", "active", "")
		warns, err := rt.BackupReplace(progress.With(ctx, j.reporter("unpack")), v.ID, sent.src)
		s.quota.Changed(v.ID)
		if err != nil {
			fail("Unpacking", err, false)
			return
		}
		j.warn(warns...)
		if err := s.fixCopyProperties(ctx, rt, v, true); err != nil {
			j.warn("Could not adjust server.properties: " + err.Error())
		}
		j.set("unpack", "done", "Everything replaced")
	} else {
		// configs and plugins: through the file manager's upload and extract,
		// which every agent has
		j.set("send", "active", "")
		j.set("unpack", "active", "")
		n, err := s.applyRefresh(ctx, srcRT, src.ID, file, res.Size, rt, v.ID, j.reporter("send"))
		s.quota.Changed(v.ID)
		if err != nil {
			j.set("send", "done", "")
			fail("Putting the files in place", err, false)
			return
		}
		j.set("send", "done", "")
		j.set("unpack", "done", fmt.Sprintf("%d folders and files replaced; the world was kept", n))
	}

	if in.Anonymise {
		j.set("anonymise", "active", "")
		ar, err := privacy.Anonymise(ctx, rt, v.ID)
		if err != nil {
			fail("Anonymising", err, true)
			return
		}
		j.warn(ar.Warnings...)
		j.set("anonymise", "done", fmt.Sprintf("%d players, %d files renamed, %d lists rewritten", ar.Players, ar.Files, ar.Lists))
	}
	j.set("finish", "active", "")
	j.set("finish", "done", "")
	scope := "everything"
	if in.Scope == refreshConfigs {
		scope = "configs and plugins"
	}
	j.end("", fmt.Sprintf("Refreshed %s from %s (%s).", v.Name, src.Name, scope))
}

// DELETE /servers/{id}/copy-of: the test copy becomes a server of its own.
func (s *Server) unlinkCopy(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if v.CopyOf == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if j := s.xfer.get(v.ID); j != nil && j.running() {
		problem(w, http.StatusConflict, "Wait for the refresh to finish.")
		return
	}
	if err := s.store.SetCopyOf(r.Context(), v.ID, ""); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.copy_unlinked", v.ID, "was a test copy of "+v.CopyOf)
	w.WriteHeader(http.StatusNoContent)
}

// ---- move ----

type moveInput struct {
	NodeID string `json:"node_id"`
	// KeepSource leaves the old folder on the old node (not deleted).
	KeepSource bool `json:"keep_source"`
	DryRun     bool `json:"dry_run"`
}

// movePort keeps the server's port when it is free on the target node, or
// picks a new one.
func (s *Server) movePort(ctx context.Context, v *store.Server, nodeID string) (int, error) {
	used, err := s.store.UsedPorts(ctx, nodeID)
	if err != nil {
		return 0, err
	}
	if !used[v.Port] {
		if !s.nodes.IsLocal(nodeID) || portFree(v.Port) {
			return v.Port, nil
		}
	}
	return s.freePort(ctx, nodeID, s.nodes.IsLocal(nodeID))
}

// POST /servers/{id}/move
func (s *Server) moveServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	srcRT := s.runtimeFor(w, v)
	if srcRT == nil {
		return
	}
	if s.bk == nil {
		problem(w, http.StatusConflict, "Moves need the backup service, which runs with a local node.")
		return
	}
	var in moveInput
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	if in.NodeID == v.NodeID {
		problem(w, http.StatusUnprocessableEntity, "The server is already on that node. Pick another one.")
		return
	}
	if msg := s.copyBusy(v, srcRT); msg != "" {
		problem(w, http.StatusConflict, msg)
		return
	}
	node, dstRT, code, msg := s.targetNode(ctx, in.NodeID, v)
	if msg != "" {
		problem(w, code, msg)
		return
	}
	if p := s.sendProblem(ctx, dstRT, node.Name); p != "" {
		problem(w, http.StatusConflict, p)
		return
	}
	if s.bk.HasDatabase(ctx, v.ID) {
		problem(w, http.StatusConflict, v.Name+" has its own database, which cannot be moved yet. Take a backup with the database, delete the database's data (Database tab), move the server, then turn the database on again and restore the backup.")
		return
	}
	used, err := s.store.UsedPorts(ctx, node.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var taken []string
	for _, p := range v.ExtraPorts {
		if used[p.Port] {
			taken = append(taken, fmt.Sprint(p.Port))
		}
	}
	if len(taken) > 0 {
		problem(w, http.StatusConflict, "Extra ports "+strings.Join(taken, ", ")+" are already used on "+node.Name+". Change or remove them in the server's settings first.")
		return
	}
	backups, err := s.store.Backups(ctx, v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var onNode []*store.Backup
	var backupBytes int64
	for _, b := range backups {
		if b.Status == store.BackupDone && b.File != "" {
			onNode = append(onNode, b)
			backupBytes += b.Size
		}
	}
	if p := s.copySpace(ctx, srcRT, v.ID, dstRT, false, backupBytes); p != "" {
		problem(w, http.StatusConflict, p)
		return
	}
	port, err := s.movePort(ctx, v, node.ID)
	if err != nil {
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	plan := transferPlan{NodeName: node.Name, Port: port, Warnings: []string{}}
	if port != v.Port {
		plan.PortNote = fmt.Sprintf("Port %d is taken on %s; the server gets port %d. Players who join through a hostname keep working; players who type the address with the port need the new one.", v.Port, node.Name, port)
	}
	if !isStopped(srcRT, v.ID) {
		plan.Warnings = append(plan.Warnings, v.Name+" is stopped for the move and started again on "+node.Name+".")
	}
	if len(onNode) > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("%d backups (%s) move along.", len(onNode), backupfs.HumanBytes(backupBytes)))
	}
	if a, err := s.store.SFTPAccount(ctx, v.ID); err == nil && a.Enabled && !s.agentFeature(ctx, node.ID, nodeapi.FeatureSFTP) {
		plan.Warnings = append(plan.Warnings, "The agent on "+node.Name+" does not serve SFTP yet; SFTP logins for this server stop working until it is updated.")
	}
	if in.DryRun {
		writeJSON(w, http.StatusOK, plan)
		return
	}
	unlock, err := s.bk.TryLock(v.ID, backup.Operation{Kind: "move", Step: "preparing"})
	if err != nil {
		problem(w, http.StatusConflict, "A backup, restore or other task is running for this server; wait for it to finish.")
		return
	}
	rec := &store.ServerTransfer{ServerID: v.ID, Kind: store.TransferMove, FromNode: v.NodeID, ToNode: node.ID}
	j := newTransferJob(rec,
		transferStep{ID: "stop", Label: "Stop the server"},
		transferStep{ID: "archive", Label: "Archive the server"},
		transferStep{ID: "send", Label: "Copy the archive to " + node.Name},
		transferStep{ID: "unpack", Label: "Unpack and check the files"},
		transferStep{ID: "backups", Label: "Move the backups"},
		transferStep{ID: "switch", Label: "Switch to " + node.Name},
		transferStep{ID: "cleanup", Label: "Remove the files from the old node"},
		transferStep{ID: "start", Label: "Start the server"},
	)
	j.warn(plan.Warnings...)
	if plan.PortNote != "" {
		j.warn(plan.PortNote)
	}
	if !s.startTransfer(w, r, rec, j, map[string]any{"node_id": node.ID, "keep_source": in.KeepSource, "port": port}) {
		unlock()
		return
	}
	u := userFrom(r)
	oldName := s.nodeNames(ctx)[v.NodeID]
	s.store.Audit(ctx, u.ID, "server.move", v.ID, fmt.Sprintf("from %s to %s, port %d -> %d", oldName, node.Name, v.Port, port))
	srcRT.Note(v.ID, "Moving to %s.", node.Name)
	go func() {
		defer unlock()
		ctx, cancel := jobContext()
		defer cancel()
		final := s.runMove(ctx, j, v, srcRT, dstRT, node, oldName, port, onNode, in.KeepSource)
		s.finishTransfer(j, u.ID, "server.move", v.ID, final, "Move to "+node.Name)
	}()
	writeJSON(w, http.StatusAccepted, j.view())
}

// runMove moves v; it returns the runtime the server ends up on.
func (s *Server) runMove(ctx context.Context, j *transferJob, v *store.Server, srcRT, dstRT nodes.Runtime, node *store.Node, oldName string, port int, onNode []*store.Backup, keepSource bool) nodes.Runtime {
	file := transferFile(j.rec.ID)
	release, err := srcRT.Hold(v.ID, "it is being moved to "+node.Name)
	if err != nil {
		j.end("Could not hold the server: "+err.Error()+". Nothing was changed.", "")
		return srcRT
	}
	released := false
	unhold := func() {
		if !released {
			release()
			released = true
		}
	}
	defer unhold()
	dstRelease := func() {}
	var sent *sentArchive
	var copied []string // backup files placed on the target
	wasRunning := false
	targetTouched := false
	fail := func(step string, err error) nodes.Runtime {
		dstRelease()
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if sent != nil {
			sent.cleanup(cctx)
		}
		_ = srcRT.BackupRemove(cctx, v.ID, file)
		left := ""
		if targetTouched {
			for _, f := range copied {
				_ = dstRT.BackupRemove(cctx, v.ID, f)
			}
			if err := dstRT.Delete(cctx, v.ID); err != nil {
				left = " Files copied to " + node.Name + " could not be removed (" + err.Error() + "); they are in its servers folder under " + v.ID + "."
			}
		}
		msg := fmt.Sprintf("%s: %v. The server stayed on %s, unchanged.%s", step, err, oldName, left)
		unhold()
		if wasRunning {
			if cur, err := s.store.Server(cctx, v.ID); err == nil {
				spec := cur.Spec()
				spec.IgnoreMemory = true // it ran here until now
				if err := srcRT.Start(spec); err != nil {
					msg += " It could not be started again: " + err.Error() + "."
				} else {
					msg += " It was started again."
				}
			}
		}
		j.end(msg, "")
		return srcRT
	}

	// stop
	j.set("stop", "active", "")
	switch st, _ := srcRT.Status(v.ID); st {
	case serverrt.StateStopped, serverrt.StateCrashed, serverrt.StateFailed:
		j.skip("stop", "Not running")
	case serverrt.StateUnknown:
		return fail("Stopping", errors.New("the node is offline"))
	default:
		wasRunning = true
		s.bk.SetStep(v.ID, "stopping")
		if err := srcRT.Stop(v.ID); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
			return fail("Stopping", err)
		}
		if !srcRT.WaitStopped(v.ID, migrateStopTimeout) {
			return fail("Stopping", fmt.Errorf("the server did not stop within %s", migrateStopTimeout))
		}
		j.set("stop", "done", "")
	}

	// archive
	j.set("archive", "active", "")
	res, err := s.bk.Snapshot(ctx, backup.SnapshotRequest{Server: v, File: file, Progress: j.reporter("archive")})
	if err != nil {
		return fail("Archiving", err)
	}
	j.warn(res.Warnings...)
	j.set("archive", "done", backupfs.HumanBytes(res.Size))

	// send
	j.set("send", "active", "")
	s.bk.SetStep(v.ID, "copying")
	moved := *v
	moved.NodeID, moved.Port = node.ID, port
	targetTouched = true
	if err := register(ctx, dstRT, &moved); err != nil {
		return fail("Preparing "+node.Name, err)
	}
	if rel, err := dstRT.Hold(v.ID, "it is being moved here"); err == nil {
		dstRelease = rel
	}
	sent, err = s.sendArchive(ctx, srcRT, v.ID, file, res.Size, res.SHA256, dstRT, v.ID, j.rec.ID+".tar.zst", j.reporter("send"))
	if err != nil {
		return fail("Copying the archive", err)
	}
	j.set("send", "done", "")

	// unpack: the SHA-256 is checked while the files are extracted
	j.set("unpack", "active", "")
	warns, err := dstRT.BackupReplace(progress.With(ctx, j.reporter("unpack")), v.ID, sent.src)
	if err != nil {
		return fail("Unpacking on "+node.Name, err)
	}
	j.warn(warns...)
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
	sent.cleanup(cctx)
	cancel()
	sent = nil
	j.set("unpack", "done", "Checksum verified")

	// backups that are on the old node's disk come along
	j.set("backups", "active", "")
	var relocate []backupMove
	if len(onNode) == 0 {
		j.skip("backups", "None on the node's disk")
	} else {
		for k, b := range onNode {
			j.set("backups", "active", fmt.Sprintf("%d of %d", k+1, len(onNode)))
			mv, err := s.moveBackup(ctx, b, srcRT, dstRT, j.reporter("backups"))
			if err != nil {
				return fail("Moving the backup from "+b.CreatedAt.UTC().Format("2006-01-02 15:04"), err)
			}
			if mv.toNode {
				copied = append(copied, b.File)
			} else {
				relocate = append(relocate, mv)
			}
		}
		detail := fmt.Sprintf("%d moved", len(onNode))
		if len(relocate) > 0 {
			detail = fmt.Sprintf("%d moved, %d kept in S3 only", len(onNode)-len(relocate), len(relocate))
		}
		j.set("backups", "done", detail)
	}

	// switch: one update; from here on the server is on the new node
	j.set("switch", "active", "")
	if err := s.store.MoveServer(ctx, v.ID, node.ID, port); err != nil {
		return fail("Switching the node", err)
	}
	for _, mv := range relocate {
		// the archive is in S3; the old node's copy goes with the cleanup
		if err := s.store.SetBackupLocation(context.WithoutCancel(ctx), mv.b.ID, "", mv.key); err != nil {
			j.warn("Could not update the backup from " + mv.b.CreatedAt.UTC().Format("2006-01-02 15:04") + ": " + err.Error())
		}
	}
	dstRelease()
	unhold()
	if s.sftp != nil {
		s.sftp.Kick(v.ID)
	}
	s.proxyChanged()
	s.quota.Forget(v.ID)
	s.quota.Changed(v.ID)
	cur, err := s.store.Server(context.WithoutCancel(ctx), v.ID)
	if err != nil {
		cur = &moved
	}
	if err := s.fixCopyProperties(ctx, dstRT, cur, false); err != nil {
		j.warn("Could not adjust server.properties: " + err.Error())
	}
	j.set("switch", "done", "")

	// the old node's copy goes once the new one is in place and checked
	j.set("cleanup", "active", "")
	cctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	_ = srcRT.BackupRemove(cctx, v.ID, file)
	if keepSource {
		j.skip("cleanup", "Kept on "+oldName+" as asked")
		j.warn("The old folder is still on " + oldName + " (servers folder, " + v.ID + "). Delete it there by hand once you no longer need it.")
		_ = srcRT.BackupRemove(cctx, v.ID, "")
	} else {
		var errs []string
		if err := srcRT.Delete(cctx, v.ID); err != nil {
			errs = append(errs, err.Error())
		}
		if err := srcRT.BackupRemove(cctx, v.ID, ""); err != nil {
			errs = append(errs, err.Error())
		}
		if len(errs) > 0 {
			j.warn("The files on " + oldName + " could not all be removed: " + strings.Join(errs, "; ") + ". They are in its servers and backups folders under " + v.ID + ".")
			j.set("cleanup", "failed", "")
		} else {
			j.set("cleanup", "done", "")
		}
	}
	cancel()

	// start again where it was running
	if !wasRunning {
		j.skip("start", "It was not running")
	} else {
		j.set("start", "active", "")
		err := s.quota.CheckStart(ctx, cur)
		if err == nil {
			err = dstRT.Start(cur.Spec())
		}
		if err != nil {
			j.warn("The server could not be started on " + node.Name + ": " + err.Error())
			j.set("start", "failed", "")
		} else {
			j.set("start", "done", "")
		}
	}
	result := fmt.Sprintf("Moved %s from %s to %s.", v.Name, oldName, node.Name)
	if port != v.Port {
		result += fmt.Sprintf(" Its port changed from %d to %d.", v.Port, port)
	}
	j.end("", result)
	return dstRT
}

// backupMove is how one backup reaches the new node: as a file there
// (toNode), or kept only in S3 under key.
type backupMove struct {
	b      *store.Backup
	toNode bool
	key    string
}

// moveBackup copies a backup's archive to the server's new node, checked by
// size and SHA-256. When the new node's agent cannot receive files, the
// backup stays in S3 only (uploaded there first unless it already is).
func (s *Server) moveBackup(ctx context.Context, b *store.Backup, srcRT, dstRT nodes.Runtime, report progress.Func) (backupMove, error) {
	canStore := false
	if _, ok := dstRT.(backup.StoreNode); ok {
		canStore = true
	} else if rn, ok := dstRT.(backup.ReceiveNode); ok {
		canStore, _ = rn.CanReceiveBackups()
	}
	if canStore {
		if len(b.SHA256) != 64 {
			return backupMove{}, errors.New("the backup has no checksum to check the copy against")
		}
		if _, err := s.sendArchive(ctx, srcRT, b.ServerID, b.File, b.Size, b.SHA256, dstRT, b.ServerID, "", report); err != nil {
			return backupMove{}, err
		}
		return backupMove{b: b, toNode: true}, nil
	}
	if b.RemoteKey != "" {
		return backupMove{b: b, key: b.RemoteKey}, nil
	}
	t := s.bk.BackupTarget(ctx, b.ServerID, b.File)
	if t == nil {
		return backupMove{}, errors.New("the new node's agent cannot receive backups and S3 storage is not set up")
	}
	if err := srcRT.BackupUpload(progress.With(ctx, report), b.ServerID, b.File, *t); err != nil {
		return backupMove{}, fmt.Errorf("upload to S3: %w", err)
	}
	return backupMove{b: b, key: t.Key}, nil
}

// portFree reports whether a TCP port can be opened on this host.
func portFree(p int) bool {
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
	if err != nil {
		return false
	}
	ln.Close()
	return true
}

// nodeOnline reports whether a remote node's agent is connected.
func (s *Server) nodeOnline(id string) bool {
	if s.onlineHook != nil {
		return s.onlineHook(id)
	}
	on, _ := s.hub.Online(id)
	return on
}
