package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/migrate"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Changing a server's software or Minecraft version ("Change version or
// software"). The plan (GET /servers/{id}/migrate/plan) says what the change
// does without touching anything: consequences of the software family change
// (internal/migrate), a downgrade, the Java switch, which plugins or mods have
// a version for the target, and whether a backup fits. Applying it (POST
// /servers/{id}/migrate) runs a job: stop the server, take a backup and wait
// for it, install the new software the way a reinstall does, then optionally
// replace each plugin or mod with its version for the target, the way the
// Plugins tab updates them. The backup is the way back: restoring it also puts
// the server's software record back (afterRestore).
//
// Admin-only, like reinstalling: the new jar runs as the panel user on native
// servers. The job runs on the panel and drives the server's node through
// nodes.Runtime, so it works the same for remote nodes.

// migrations keeps the running (and last) job of each server.
type migrations struct {
	mu   sync.Mutex
	jobs map[string]*migrationJob // server id
	// poll is how often the job checks on the install (shorter in tests)
	poll time.Duration
}

func newMigrations() *migrations {
	return &migrations{jobs: map[string]*migrationJob{}, poll: time.Second}
}

func (m *migrations) get(id string) *migrationJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.jobs[id]
}

// ---- the plan ----

type migrateInput struct {
	Software string `json:"software"`
	Version  string `json:"version"`
	Build    string `json:"build"`
}

// javaChange: the Java the target needs against what the server uses.
type javaChange struct {
	From    int    `json:"from"`
	To      int    `json:"to"`
	Changes bool   `json:"changes"`
	Detail  string `json:"detail"`
	// Problem: the node has no Java that fits (native) or the server uses a
	// custom Docker image (a warning)
	Problem string `json:"problem,omitempty"`
}

// Addon statuses in the plan.
const (
	addonAvailable    = "available"     // a version for the target exists (To)
	addonCurrent      = "current"       // the installed version already supports the target
	addonNotAvailable = "not_available" // found, but no version for the target
	addonUnknown      = "unknown"       // not found on Modrinth or Hangar: check by hand
	addonNotLoaded    = "not_loaded"    // the target does not load this folder at all
)

// addonCheck is one jar in plugins/ or mods/ and what it has for the target.
type addonCheck struct {
	File      string `json:"file"`
	Enabled   bool   `json:"enabled"`
	Source    string `json:"source,omitempty"`
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title,omitempty"`
	URL       string `json:"url,omitempty"`
	Version   string `json:"version,omitempty"` // installed
	Status    string `json:"status"`
	// the version that would be installed (available)
	TargetID      string `json:"target_id,omitempty"`
	TargetVersion string `json:"target_version,omitempty"`
	Note          string `json:"note,omitempty"`

	ver       *addons.Version // TargetID, with its file
	versionID string          // installed version
	channel   string          // of the installed version
}

type addonReport struct {
	Label string       `json:"label"` // Plugins, Mods
	Dir   string       `json:"dir"`
	Items []addonCheck `json:"items"`
	// Checked: the jars were looked up for the target (false: the target does
	// not load them, see the consequences)
	Checked     bool   `json:"checked"`
	Truncated   bool   `json:"truncated"`
	LookupError string `json:"lookup_error,omitempty"`
}

type backupCheck struct {
	Available bool   `json:"available"`
	Problem   string `json:"problem,omitempty"`
}

// migratePlan is the answer of the plan step; apply recomputes it.
type migratePlan struct {
	From migrate.Side `json:"from"`
	To   migrate.Side `json:"to"`
	migrate.Verdict
	Java    javaChange   `json:"java"`
	Addons  *addonReport `json:"addons"`
	Backup  backupCheck  `json:"backup"`
	Running bool         `json:"running"` // the change stops it first
	// EULARequired: accept_eula must be set (every game server)
	EULARequired bool `json:"eula_required"`
	// Unverified: the jar has no checksum; allow_unverified must be set
	Unverified bool   `json:"unverified"`
	NodeName   string `json:"node_name"`

	art *craterapi.Artifact
	pTo addons.Platform
}

// planError is a refusal of the plan request itself (bad input, the API is down).
type planError struct {
	status int
	msg    string
}

func (e *planError) Error() string { return e.msg }

func (s *Server) busyReason(v *store.Server, rt nodes.Runtime) string {
	if j := s.mig.get(v.ID); j != nil && j.running() {
		return "A software change is already running for this server."
	}
	if s.bk != nil {
		if op := s.bk.Current(v.ID); op != nil {
			return "A " + op.Kind + " is running for this server; wait for it to finish."
		}
	}
	switch st, _ := rt.Status(v.ID); st {
	case serverrt.StateInstalling:
		return "The server is installing; wait for the install to finish."
	case serverrt.StateUnknown:
		return "The node is offline: its agent is not connected."
	}
	if held := rt.Held(v.ID); held != "" {
		return "The server is busy: " + held + "."
	}
	if v.InstallState != store.InstallInstalled {
		return "The server is not installed. Reinstall it, or restore a backup, before changing its software."
	}
	return ""
}

// migrationPlan works out what changing v to in means. Nothing is changed.
func (s *Server) migrationPlan(ctx context.Context, v *store.Server, rt nodes.Runtime, in migrateInput) (*migratePlan, error) {
	in.Software = strings.ToLower(strings.TrimSpace(in.Software))
	in.Version, in.Build = strings.TrimSpace(in.Version), strings.TrimSpace(in.Build)
	if in.Version == "" {
		in.Version = "latest"
	}
	if in.Build == "" {
		in.Build = "latest"
	}
	if !slugRe.MatchString(in.Software) {
		return nil, &planError{http.StatusUnprocessableEntity, "Pick a server software."}
	}
	if !versionRe.MatchString(in.Version) || !versionRe.MatchString(in.Build) {
		return nil, &planError{http.StatusUnprocessableEntity, "Pick a version."}
	}
	e, err := s.settings(ctx)
	if err != nil {
		return nil, err
	}
	actx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	list, err := s.api.Software(actx, e.CrateriumAPI)
	if err != nil {
		return nil, &planError{http.StatusBadGateway, "The Craterium API is not reachable: " + err.Error()}
	}
	from := migrate.Side{Software: v.Software, Name: v.Software, Kind: v.Kind, Version: v.MCVersion, Build: v.Build, Stable: true}
	var to *migrate.Side
	for _, sw := range list {
		if sw.ID == v.Software {
			from.Name = sw.Name
		}
		if sw.ID == in.Software {
			if !sw.DownloadsAvailable {
				return nil, &planError{http.StatusUnprocessableEntity, sw.Name + " is listed but cannot be downloaded from this Craterium API."}
			}
			to = &migrate.Side{Software: sw.ID, Name: sw.Name, Kind: sw.Category}
		}
	}
	if to == nil {
		return nil, &planError{http.StatusUnprocessableEntity, "Unknown software " + in.Software + "."}
	}
	b, err := s.api.Build(actx, e.CrateriumAPI, in.Software, in.Version, in.Build)
	if err != nil {
		return nil, &planError{http.StatusUnprocessableEntity, fmt.Sprintf("%s %s (build %s) was not found on the Craterium API.", to.Name, in.Version, in.Build)}
	}
	art, err := b.Artifact()
	if err != nil {
		return nil, &planError{http.StatusUnprocessableEntity, capitalize(err.Error()) + "."}
	}
	to.Version, to.Build = b.Version, b.ID
	to.Stable = to.Kind == "proxy" || migrate.StableMC(b.Version)

	p := &migratePlan{From: from, To: *to, Verdict: migrate.Judge(from, *to), art: art,
		EULARequired: to.Kind != "proxy", Unverified: !art.Verified(), NodeName: s.nodeNames(ctx)[v.NodeID]}
	if st, _ := rt.Status(v.ID); st == serverrt.StateRunning || st == serverrt.StateStarting || st == serverrt.StateStopping {
		p.Running = true
	}
	if msg := s.busyReason(v, rt); msg != "" {
		p.Blockers = append(p.Blockers, msg)
	}

	// Java: what the install will pick (serverrt.install)
	need := b.JavaMin
	if to.Kind != "proxy" {
		if j, err := s.api.JavaFor(actx, e.CrateriumAPI, b.Version); err == nil && j > need {
			need = j
		}
	}
	if need == 0 {
		need = 21
	}
	p.Java = javaChange{From: v.JavaMajor, To: need, Changes: need != v.JavaMajor}
	switch {
	case !p.Java.Changes:
		p.Java.Detail = fmt.Sprintf("Stays on Java %d.", need)
	case v.JavaMajor == 0:
		p.Java.Detail = fmt.Sprintf("Needs Java %d; Craterium picks it during the change.", need)
	default:
		p.Java.Detail = fmt.Sprintf("Needs Java %d; the server uses Java %d now. Craterium switches it during the change.", need, v.JavaMajor)
	}
	if v.Runtime == "docker" {
		if v.DockerImage != "" && p.Java.Changes {
			p.Java.Problem = fmt.Sprintf("The server uses its own Docker image (%s). Make sure it has Java %d, or clear the image in Runtime settings to use Craterium's.", v.DockerImage, need)
		}
	} else if msg := s.nodeJavaProblem(ctx, v.NodeID, need); msg != "" {
		p.Java.Problem = msg
		p.Blockers = append(p.Blockers, msg)
	}

	// the backup comes first; refuse now when it cannot be taken
	if s.bk == nil {
		p.Backup.Problem = "Backups are not available on this panel, and the change needs one first."
		p.Blockers = append(p.Blockers, p.Backup.Problem)
	} else if err := s.bk.CheckSpace(ctx, v); err != nil {
		p.Backup.Problem = capitalize(err.Error()) + "."
		p.Blockers = append(p.Blockers, p.Backup.Problem)
	} else {
		p.Backup.Available = true
	}

	pFrom := addons.For(v.Software, v.Kind, v.MCVersion)
	p.pTo = addons.For(to.Software, to.Kind, to.Version)
	if pFrom.Supported {
		p.Addons = s.checkAddons(ctx, v, rt, pFrom, p.pTo, p.AddonsCarry)
	}
	return p, nil
}

// nodeJavaProblem says why a native server on the node could not get Java
// need, from the Java runtimes the node reported ("" = fine or unknown).
func (s *Server) nodeJavaProblem(ctx context.Context, nodeID string, need int) string {
	n, err := s.store.Node(ctx, nodeID)
	if err != nil {
		return ""
	}
	var info struct {
		Java []protocol.JavaRuntime `json:"java"`
	}
	if json.Unmarshal(n.Info, &info) != nil || info.Java == nil {
		return ""
	}
	var have []string
	for _, j := range info.Java {
		if j.Major >= need {
			return ""
		}
		have = append(have, fmt.Sprint(j.Major))
	}
	found := "no Java"
	if len(have) > 0 {
		found = "Java " + strings.Join(have, ", ")
	}
	return fmt.Sprintf("The target needs Java %d or newer, but the node %s has %s. Install a JDK (e.g. Eclipse Temurin %d) on it and restart the panel or agent first.", need, n.Name, found, need)
}

// addonLookups bounds the per-project lookups of one plan.
const addonLookups = 4

// checkAddons lists the jars in pFrom.Dir and, when the target loads them
// (carry), finds their version for pTo: tracked jars by their install record,
// the rest by sha512 on Modrinth (one batch call each for the current version
// and the newest for the target), Hangar plugins by their project. Answers are
// cached by the addons client.
func (s *Server) checkAddons(ctx context.Context, v *store.Server, rt nodes.Runtime, pFrom, pTo addons.Platform, carry bool) *addonReport {
	rep := &addonReport{Label: pFrom.Label, Dir: pFrom.Dir, Items: []addonCheck{}}
	scan, err := scanAddons(ctx, v, rt, pFrom.Dir)
	if err != nil {
		rep.LookupError = "Could not list " + pFrom.Dir + "/: " + err.Error()
		return rep
	}
	rep.Truncated = scan.Truncated
	records, _ := s.store.AddonInstalls(ctx, v.ID, pFrom.Dir)
	bySHA := map[string]*store.AddonInstall{}
	for _, a := range records {
		if a.SHA512 != "" {
			bySHA[a.SHA512] = a
		}
		if a.SHA256 != "" {
			bySHA[a.SHA256] = a
		}
	}
	for _, j := range scan.Jars {
		it := addonCheck{File: j.Name, Enabled: j.Enabled, Status: addonUnknown}
		if a := cmpOrNil(bySHA[j.SHA512], bySHA[j.SHA256]); a != nil {
			it.Source, it.ProjectID, it.versionID, it.Version = a.Source, a.ProjectID, a.VersionID, a.VersionName
		}
		rep.Items = append(rep.Items, it)
	}
	if len(rep.Items) == 0 {
		return rep
	}
	carry = carry && pTo.Supported && pTo.Dir == pFrom.Dir
	if !carry {
		for i := range rep.Items {
			rep.Items[i].Status = addonNotLoaded
		}
		return rep
	}
	rep.Checked = true
	fail := func(err error) {
		if rep.LookupError == "" {
			var ae *addons.Error
			if errors.As(err, &ae) {
				rep.LookupError = ae.Message
			} else {
				rep.LookupError = "The plugin sites could not be asked."
			}
		}
	}

	// Modrinth, by hash: what is installed, and the newest for the target
	var hashes []string
	for i, it := range rep.Items {
		if it.Source != addons.Hangar {
			hashes = append(hashes, scan.Jars[i].SHA512)
		}
	}
	found, err := s.addons.Identify(ctx, pFrom, hashes)
	if err != nil {
		fail(err)
	}
	var updates map[string]addons.Version
	if err == nil && len(found) > 0 {
		if updates, err = s.addons.Updates(ctx, pTo, hashes); err != nil {
			fail(err)
		}
	}
	type lookup struct {
		i   int
		run func() (*addons.Version, string)
	}
	var later []lookup
	var ids []string
	for i := range rep.Items {
		it := &rep.Items[i]
		h := strings.ToLower(scan.Jars[i].SHA512)
		if it.Source == addons.Hangar {
			continue
		}
		mv, ok := found[h]
		if !ok {
			if it.Source == addons.Modrinth && err == nil {
				// tracked, but Modrinth no longer knows the file
				it.Status = addonUnknown
				it.Note = "Installed from Modrinth, but Modrinth no longer lists this file. Check it by hand."
			} else if err == nil {
				it.Note = "Not found on Modrinth or Hangar. Check it on its own site."
			}
			continue
		}
		it.Source, it.ProjectID, it.versionID, it.Version, it.channel = addons.Modrinth, mv.ProjectID, mv.ID, mv.Number, mv.Channel
		ids = append(ids, mv.ProjectID)
		if updates == nil {
			continue // the lookup failed; stays unknown
		}
		nv, ok := updates[h]
		switch {
		case !ok || !nv.Compatible || nv.File == nil || nv.File.External != "":
			it.Status = addonNotAvailable
		case addons.UpdateAllowed(mv.Channel, nv.Channel, false):
			it.setTarget(&nv)
		default:
			// the newest is a pre-release: the newest on the installed channel
			project, channel := mv.ProjectID, mv.Channel
			later = append(later, lookup{i, func() (*addons.Version, string) {
				list, err := s.addons.Versions(ctx, pTo, addons.Modrinth, project, false)
				if err != nil {
					fail(err)
					return nil, "lookup failed"
				}
				if nv := addons.LatestUpdate(list, channel, false); nv != nil {
					return nv, ""
				}
				return nil, "Only pre-release versions support the target."
			}})
		}
	}
	// Hangar: by the project the panel installed it from
	for i := range rep.Items {
		it := &rep.Items[i]
		if it.Source != addons.Hangar {
			continue
		}
		if pTo.Hangar == "" {
			it.Note = "Hangar has no versions for " + pTo.Label + " on this software; check the plugin's page."
			continue
		}
		project, installed := it.ProjectID, it.versionID
		later = append(later, lookup{i, func() (*addons.Version, string) {
			list, err := s.addons.Versions(ctx, pTo, addons.Hangar, project, false)
			if err != nil {
				fail(err)
				return nil, "lookup failed"
			}
			// the installed version is listed for the target: nothing to do
			for k := range list {
				if list[k].ID == installed && list[k].Compatible {
					return &list[k], ""
				}
			}
			// else the newest on the installed version's channel (a snapshot
			// gets snapshots too), or the newest release
			channel := ""
			if cur, err := s.addons.Version(ctx, pFrom, addons.Hangar, project, installed); err == nil {
				channel = cur.Channel
			}
			if nv := addons.LatestUpdate(list, channel, false); nv != nil {
				return nv, ""
			}
			if nv := addons.Latest(list); nv != nil {
				return nv, ""
			}
			return nil, ""
		}})
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, addonLookups)
	for _, l := range later {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			nv, note := l.run()
			mu.Lock()
			defer mu.Unlock()
			it := &rep.Items[l.i]
			switch {
			case nv != nil:
				it.setTarget(nv)
			case note == "lookup failed":
				it.Status = addonUnknown
			default:
				it.Status, it.Note = addonNotAvailable, note
			}
		}()
	}
	wg.Wait()

	// titles and links
	if heads, err := s.addons.Projects(ctx, ids); err == nil {
		for i := range rep.Items {
			it := &rep.Items[i]
			if h, ok := heads[it.ProjectID]; ok && it.Source == addons.Modrinth {
				it.Title, it.URL = h.Title, h.URL
			}
		}
	}
	for i := range rep.Items {
		it := &rep.Items[i]
		if it.Source == addons.Hangar && pTo.Has(addons.Hangar) {
			if proj, err := s.addons.Project(ctx, pTo, addons.Hangar, it.ProjectID); err == nil {
				it.Title, it.URL = proj.Title, proj.URL
			}
		}
		if it.Status == addonNotAvailable && it.Note == "" {
			it.Note = "No version on " + sourceName(it.Source) + " lists " + cmpOr(pTo.GameVersion, "this software") + ". It may still work; check the plugin's page."
		}
	}
	return rep
}

func (it *addonCheck) setTarget(nv *addons.Version) {
	if nv.ID == it.versionID {
		it.Status = addonCurrent
		it.Note = "The installed version already supports the target."
		return
	}
	it.Status, it.TargetID, it.TargetVersion, it.ver = addonAvailable, nv.ID, nv.Number, nv
}

func cmpOrNil(a, b *store.AddonInstall) *store.AddonInstall {
	if a != nil {
		return a
	}
	return b
}

// migrateTarget loads {id} and its runtime.
func (s *Server) migrateTarget(w http.ResponseWriter, r *http.Request) (*store.Server, nodes.Runtime) {
	v := s.loadServer(w, r)
	if v == nil {
		return nil, nil
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return nil, nil
	}
	return v, rt
}

func (s *Server) planProblem(w http.ResponseWriter, r *http.Request, err error) {
	var pe *planError
	if errors.As(err, &pe) {
		problem(w, pe.status, pe.msg)
		return
	}
	s.internal(w, r, err)
}

// GET /servers/{id}/migrate/plan?software=&version=&build= (or POST with a body)
func (s *Server) migratePlanHandler(w http.ResponseWriter, r *http.Request) {
	v, rt := s.migrateTarget(w, r)
	if v == nil {
		return
	}
	in := migrateInput{Software: r.URL.Query().Get("software"), Version: r.URL.Query().Get("version"), Build: r.URL.Query().Get("build")}
	if r.Method == http.MethodPost && !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	p, err := s.migrationPlan(ctx, v, rt, in)
	if err != nil {
		s.planProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ---- applying it ----

type migrateApply struct {
	migrateInput
	UpdatePlugins    bool `json:"update_plugins"`
	AcceptEULA       bool `json:"accept_eula"`
	AllowUnverified  bool `json:"allow_unverified"`
	ConfirmDowngrade bool `json:"confirm_downgrade"`
	ConfirmRisks     bool `json:"confirm_risks"`
	// StartAfter starts the server once the change is done
	StartAfter bool `json:"start_after"`
}

// migrationReport is what the job stores with its record (report column).
type migrationReport struct {
	Steps      []serverrt.InstallStep `json:"steps"`
	Plugins    []pluginResult         `json:"plugins"`
	BackupNote string                 `json:"backup_note,omitempty"`
	Warnings   []string               `json:"warnings"`
}

type pluginResult struct {
	File   string `json:"file"`
	Title  string `json:"title,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Status string `json:"status"` // updated, kept, failed, skipped
	Detail string `json:"detail,omitempty"`
}

// migrationJob is one change, running or finished.
type migrationJob struct {
	mu  sync.Mutex
	rec *store.ServerMigration
	rep migrationReport
}

func (j *migrationJob) running() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.rec.Status == store.MigrationRunning
}

func (j *migrationJob) step(id, status, detail string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for k := range j.rep.Steps {
		// a step skipped from the start (stop: the server was not running) stays so
		if j.rep.Steps[k].ID == id && j.rep.Steps[k].Status != "skipped" {
			j.rep.Steps[k].Status = status
			if detail != "" || status == "active" {
				j.rep.Steps[k].Detail = detail
			}
		}
	}
}

// view is what GET /servers/{id}/migrate shows.
func (j *migrationJob) view() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	rec := *j.rec
	rep := j.rep
	rep.Steps = slices.Clone(rep.Steps)
	rep.Plugins = slices.Clone(rep.Plugins)
	return map[string]any{"migration": rec, "report": rep, "running": rec.Status == store.MigrationRunning}
}

// migrationSteps are the side effects of a change, in the order the job runs
// them; tests replace them.
type migrationSteps interface {
	// stop stops the server if it runs and keeps it from being started.
	stop(ctx context.Context) error
	// backup takes the backup and waits for it.
	backup(ctx context.Context) (*store.Backup, error)
	// install switches the record and installs the new software; on failure
	// the record is switched back.
	install(ctx context.Context) error
	// plugins replaces plugins or mods with their version for the target.
	plugins(ctx context.Context) []pluginResult
	// finish releases the server; start: start it again.
	finish(ctx context.Context, ok bool)
	// save stores the job's record.
	save(ctx context.Context)
}

// runMigration runs the steps in order: nothing is installed unless the backup
// succeeded, and a failure after it says how to go back.
func runMigration(ctx context.Context, j *migrationJob, st migrationSteps, updatePlugins bool) {
	fail := func(msg string) {
		j.mu.Lock()
		j.rec.Status, j.rec.Error = store.MigrationFailed, msg
		for k := range j.rep.Steps {
			switch j.rep.Steps[k].Status {
			case "active":
				j.rep.Steps[k].Status = "failed"
			case "pending":
				j.rep.Steps[k].Status = "skipped"
			}
		}
		j.mu.Unlock()
		st.finish(ctx, false)
		st.save(ctx)
	}

	j.step("stop", "active", "")
	if err := st.stop(ctx); err != nil {
		fail("Could not stop the server, so nothing was changed: " + err.Error() + ".")
		return
	}
	j.step("stop", "done", "")

	j.step("backup", "active", "")
	b, err := st.backup(ctx)
	if err != nil {
		fail("The backup failed, so nothing was changed: " + err.Error() + ".")
		return
	}
	j.mu.Lock()
	j.rec.BackupID = b.ID
	j.rep.BackupNote = b.Note
	j.mu.Unlock()
	j.step("backup", "done", b.Note)
	st.save(ctx)

	j.step("install", "active", "")
	if err := st.install(ctx); err != nil {
		fail(fmt.Sprintf("Installing the new software failed: %v. The server's record is back on what it ran before; restore the backup \"%s\" to put its files back exactly as they were.", err, b.Note))
		return
	}
	j.step("install", "done", "")

	if updatePlugins {
		j.step("plugins", "active", "")
		res := st.plugins(ctx)
		updated, failed := 0, 0
		for _, r := range res {
			switch r.Status {
			case "updated":
				updated++
			case "failed":
				failed++
			}
		}
		j.mu.Lock()
		j.rep.Plugins = res
		if failed > 0 {
			j.rep.Warnings = append(j.rep.Warnings, fmt.Sprintf("%d of them could not be updated; see the list. They are as they were before the change.", failed))
		}
		j.mu.Unlock()
		status := "done"
		if failed > 0 {
			status = "failed"
		}
		detail := fmt.Sprintf("%d updated, %d left as they were", updated, len(res)-updated-failed)
		if failed > 0 {
			detail += fmt.Sprintf(", %d failed", failed)
		}
		j.step("plugins", status, detail)
	}
	j.mu.Lock()
	j.rec.Status = store.MigrationDone
	j.mu.Unlock()
	st.finish(ctx, true)
	st.save(ctx)
}

// POST /servers/{id}/migrate
func (s *Server) migrateApplyHandler(w http.ResponseWriter, r *http.Request) {
	v, rt := s.migrateTarget(w, r)
	if v == nil {
		return
	}
	var in migrateApply
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	p, err := s.migrationPlan(ctx, v, rt, in.migrateInput)
	if err != nil {
		s.planProblem(w, r, err)
		return
	}
	switch {
	case len(p.Blockers) > 0:
		problem(w, http.StatusConflict, p.Blockers[0])
		return
	case p.EULARequired && !in.AcceptEULA:
		problem(w, http.StatusUnprocessableEntity, "Accept the Minecraft EULA to install "+p.To.Name+".")
		return
	case p.Downgrade && !in.ConfirmDowngrade:
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Going from %s to %s is a downgrade, which can break the world. Confirm it explicitly (confirm_downgrade).", p.From.Version, p.To.Version))
		return
	case p.Risky && !in.ConfirmRisks:
		problem(w, http.StatusUnprocessableEntity, "This change has consequences that cannot be undone without the backup. Confirm them (confirm_risks).")
		return
	}
	if !checkVerified(w, p.art, in.AllowUnverified) {
		return
	}
	unlock, err := s.bk.TryLock(v.ID, backup.Operation{Kind: "migrate", Step: "stopping"})
	if err != nil {
		problem(w, http.StatusConflict, "A backup, restore or restart is running for this server; wait for it to finish.")
		return
	}
	u := userFrom(r)
	rec := &store.ServerMigration{ServerID: v.ID, Status: store.MigrationRunning,
		FromSoftware: v.Software, FromKind: v.Kind, FromVersion: v.MCVersion, FromBuild: v.Build, FromJava: v.JavaMajor, FromLaunch: v.Launch,
		ToSoftware: p.To.Software, ToKind: p.To.Kind, ToVersion: p.To.Version, ToBuild: p.To.Build, CreatedBy: u.ID}
	j := &migrationJob{rec: rec, rep: migrationReport{Plugins: []pluginResult{}, Warnings: []string{}, Steps: []serverrt.InstallStep{
		{ID: "stop", Label: "Stop the server", Status: "pending", Progress: -1},
		{ID: "backup", Label: "Back up the server", Status: "pending", Progress: -1},
		{ID: "install", Label: fmt.Sprintf("Install %s %s", p.To.Name, p.To.Version), Status: "pending", Progress: -1},
	}}}
	if !p.Running {
		j.rep.Steps[0].Status, j.rep.Steps[0].Detail = "skipped", "Not running"
	}
	updates := in.UpdatePlugins && p.Addons != nil && p.Addons.Checked
	if updates {
		j.rep.Steps = append(j.rep.Steps, serverrt.InstallStep{ID: "plugins", Label: "Update " + strings.ToLower(p.Addons.Label), Status: "pending", Progress: -1})
	}
	s.mig.mu.Lock()
	if old := s.mig.jobs[v.ID]; old != nil && old.running() {
		s.mig.mu.Unlock()
		unlock()
		problem(w, http.StatusConflict, "A software change is already running for this server.")
		return
	}
	if err := s.store.CreateMigration(ctx, rec); err != nil {
		s.mig.mu.Unlock()
		unlock()
		s.internal(w, r, err)
		return
	}
	s.mig.jobs[v.ID] = j
	s.mig.mu.Unlock()

	detail := fmt.Sprintf("%s %s (build %s) -> %s %s (build %s)", v.Software, v.MCVersion, v.Build, p.To.Software, p.To.Version, p.To.Build)
	if updates {
		detail += ", update " + strings.ToLower(p.Addons.Label)
	}
	if p.Downgrade {
		detail += ", downgrade confirmed"
	}
	s.store.Audit(r.Context(), u.ID, "server.migrate", v.ID, detail+unverifiedNote(p.art, in.AllowUnverified))
	steps := &liveMigration{s: s, v: v, rt: rt, plan: p, in: in, user: u.ID, job: j}
	rt.Note(v.ID, "Changing %s %s to %s %s. A backup is taken first.", p.From.Name, p.From.Version, p.To.Name, p.To.Version)
	go func() {
		defer unlock()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Hour)
		defer cancel()
		runMigration(ctx, j, steps, updates)
		j.mu.Lock()
		status, msg := j.rec.Status, j.rec.Error
		j.mu.Unlock()
		if status == store.MigrationDone {
			s.store.Audit(ctx, u.ID, "server.migrate.done", v.ID, fmt.Sprintf("%s %s (build %s)", p.To.Software, p.To.Version, p.To.Build))
			rt.Note(v.ID, "Now running %s %s. The backup \"%s\" holds the files from before.", p.To.Name, p.To.Version, j.view()["report"].(migrationReport).BackupNote)
		} else {
			s.store.Audit(ctx, u.ID, "server.migrate.failed", v.ID, msg)
			rt.Note(v.ID, "\x1b[31mThe software change failed:\x1b[0m %s", msg)
		}
	}()
	writeJSON(w, http.StatusAccepted, j.view())
}

// GET /servers/{id}/migrate: the running or last change.
func (s *Server) migrateStatus(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if j := s.mig.get(v.ID); j != nil {
		writeJSON(w, http.StatusOK, j.view())
		return
	}
	rec, err := s.store.LatestMigration(r.Context(), v.ID)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, map[string]any{"migration": nil, "running": false})
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	j := &migrationJob{rec: rec}
	_ = json.Unmarshal([]byte(rec.Report), &j.rep)
	writeJSON(w, http.StatusOK, j.view())
}

// afterRestore returns what to do once backup b of v was restored: when b
// was taken on other software or another version (before a change), switch
// the server's record back to what it ran then. nil when nothing changes.
func (s *Server) afterRestore(v *store.Server, b *store.Backup, by string) func(error) {
	if b.UploadName != "" {
		return nil // from another panel: its software is not known
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := s.store.SoftwareAt(ctx, b)
	if err != nil || (m.FromSoftware == v.Software && m.FromVersion == v.MCVersion && m.FromBuild == v.Build && v.InstallState == store.InstallInstalled) {
		return nil
	}
	return func(err error) {
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := s.store.RestoreServerSoftware(ctx, m); err != nil {
			s.log.Error("switch the software back after a restore", "server", v.ID, "err", err)
			return
		}
		s.store.Audit(ctx, by, "server.migrate.rollback", v.ID, fmt.Sprintf("%s %s (build %s), from backup %s", m.FromSoftware, m.FromVersion, m.FromBuild, b.ID))
		if rt := s.nodes.For(v.NodeID); rt != nil {
			rt.Note(v.ID, "The backup was taken on %s %s; the server runs that again.", m.FromSoftware, m.FromVersion)
		}
	}
}

// RecoverMigrations marks changes that were running when the panel stopped
// as failed. Their servers' installs were interrupted too (serverrt.Restore);
// restoring the backup each took first puts them back.
func (s *Server) RecoverMigrations(ctx context.Context) {
	if err := s.store.FailRunningMigrations(ctx, "The panel stopped while the software was being changed. Restore the backup taken before the change (Backups tab) to go back."); err != nil {
		s.log.Warn("recover software changes", "err", err)
	}
}

// ---- the real steps ----

type liveMigration struct {
	s    *Server
	v    *store.Server
	rt   nodes.Runtime
	plan *migratePlan
	in   migrateApply
	user string
	job  *migrationJob

	release func() // the hold, while held
}

const migrateStopTimeout = 90 * time.Second

func (l *liveMigration) hold() error {
	if l.release != nil {
		return nil
	}
	rel, err := l.rt.Hold(l.v.ID, "its software is being changed")
	if err != nil {
		return err
	}
	l.release = rel
	return nil
}

func (l *liveMigration) unhold() {
	if l.release != nil {
		l.release()
		l.release = nil
	}
}

func (l *liveMigration) stop(context.Context) error {
	l.s.bk.SetStep(l.v.ID, "stopping")
	// held first: the proxy must not wake a sleeping server meanwhile
	if err := l.hold(); err != nil {
		return err
	}
	switch st, _ := l.rt.Status(l.v.ID); st {
	case serverrt.StateStopped, serverrt.StateCrashed, serverrt.StateFailed:
		return nil
	case serverrt.StateRunning, serverrt.StateStarting:
		if err := l.rt.Stop(l.v.ID); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
			return err
		}
	}
	if !l.rt.WaitStopped(l.v.ID, migrateStopTimeout) {
		return fmt.Errorf("the server did not stop within %s", migrateStopTimeout)
	}
	return nil
}

func (l *liveMigration) backup(ctx context.Context) (*store.Backup, error) {
	note := fmt.Sprintf("Before changing %s %s to %s %s", l.plan.From.Name, l.plan.From.Version, l.plan.To.Name, l.plan.To.Version)
	return l.s.bk.RunLocked(ctx, backup.Request{Server: l.v, Kind: store.BackupSafety, Note: note, CreatedBy: l.user})
}

func (l *liveMigration) install(ctx context.Context) error {
	l.s.bk.SetStep(l.v.ID, "installing")
	st := l.s.store
	to := l.plan.To
	if err := st.SetServerSoftware(ctx, l.v.ID, to.Software, to.Kind, to.Version, to.Build); err != nil {
		return err
	}
	// waitInstall waits for this to become installed or failed
	if err := st.SetInstallState(ctx, l.v.ID, store.InstallInstalling); err != nil {
		return err
	}
	spec := l.v.Spec()
	spec.Software, spec.Kind, spec.MCVersion, spec.Build = to.Software, to.Kind, to.Version, to.Build
	spec.InstallState = store.InstallPending
	spec.AllowUnverified = l.in.AllowUnverified
	// the install refuses a held server; it holds itself while it runs
	l.unhold()
	l.rt.Install(spec, l.in.AcceptEULA)
	err := l.waitInstall(ctx)
	if err == nil {
		if herr := l.hold(); herr != nil {
			l.job.mu.Lock()
			l.job.rep.Warnings = append(l.job.rep.Warnings, "Could not hold the server after the install: "+herr.Error())
			l.job.mu.Unlock()
		}
		return nil
	}
	// back to what it ran: the old jar is still there unless the install
	// replaced it, so the server is marked failed and the backup is the way back
	old := l.v
	bctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = st.SetServerSoftware(bctx, old.ID, old.Software, old.Kind, old.MCVersion, old.Build)
	_ = st.SetInstallResult(bctx, old.ID, store.InstallFailed, "Changing to "+to.Name+" "+to.Version+" failed: "+err.Error()+". Restore the backup taken before the change, or reinstall.",
		old.MCVersion, old.Build, old.JavaMajor, old.Launch)
	return err
}

// waitInstall waits for the install started on the node to finish. The
// record was set to installing before; the install (or, for a remote node,
// its result) sets it to installed or failed.
func (l *liveMigration) waitInstall(ctx context.Context) error {
	poll := l.s.mig.poll
	seen := false
	startBy := time.Now().Add(time.Minute)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
		state, _ := l.rt.Status(l.v.ID)
		if state == serverrt.StateInstalling {
			seen = true
			continue
		}
		rec, err := l.s.store.Server(ctx, l.v.ID)
		if err != nil {
			return err
		}
		switch rec.InstallState {
		case store.InstallInstalled:
			l.job.step("install", "active", fmt.Sprintf("%s %s, build %s, Java %d", l.plan.To.Name, rec.MCVersion, rec.Build, rec.JavaMajor))
			l.job.mu.Lock()
			l.job.rec.ToVersion, l.job.rec.ToBuild = rec.MCVersion, rec.Build
			l.job.mu.Unlock()
			return nil
		case store.InstallFailed:
			return errors.New(strings.TrimSuffix(cmpOr(rec.InstallError, "the install failed"), "."))
		}
		if !seen && time.Now().After(startBy) {
			return errors.New("the install did not start on the node")
		}
	}
}

func (l *liveMigration) plugins(ctx context.Context) []pluginResult {
	l.s.bk.SetStep(l.v.ID, "plugins")
	out := []pluginResult{}
	rep := l.plan.Addons
	if rep == nil {
		return out
	}
	v, err := l.s.store.Server(ctx, l.v.ID)
	if err != nil {
		v = l.v
	}
	for _, it := range rep.Items {
		r := pluginResult{File: it.File, Title: cmpOr(it.Title, it.File), From: it.Version, Status: "kept"}
		switch {
		case it.Status == addonCurrent:
			r.Detail = "Already supports the target."
		case it.Status == addonUnknown:
			r.Detail = "Not found on Modrinth or Hangar; left as it is. Check it by hand."
		case it.Status != addonAvailable || it.ver == nil:
			r.Detail = "No version for the target; left as it is."
		case !it.Enabled:
			r.Status, r.Detail = "skipped", "Disabled; left as it is."
		default:
			r.To = it.TargetVersion
			// the version is looked up again: the plan's answer may be cached
			ver, err := l.s.addons.Version(ctx, l.plan.pTo, it.Source, it.ProjectID, it.TargetID)
			if err == nil {
				_, err = l.s.fetchAddon(ctx, v, l.rt, l.plan.pTo, it.Source, ver, it.File, l.user)
			}
			if err != nil {
				r.Status, r.Detail = "failed", err.Error()
			} else {
				r.Status = "updated"
			}
		}
		out = append(out, r)
		l.job.mu.Lock()
		l.job.rep.Plugins = slices.Clone(out)
		l.job.mu.Unlock()
	}
	return out
}

func (l *liveMigration) finish(ctx context.Context, ok bool) {
	l.unhold()
	l.s.quota.Changed(l.v.ID)
	if !ok || !l.in.StartAfter {
		return
	}
	v, err := l.s.store.Server(ctx, l.v.ID)
	if err == nil {
		if err = l.s.quota.CheckStart(ctx, v); err == nil {
			err = l.rt.Start(v.Spec())
		}
	}
	if err != nil {
		l.rt.Note(l.v.ID, "\x1b[31mCould not start the server:\x1b[0m %v", err)
	}
}

func (l *liveMigration) save(ctx context.Context) {
	l.job.mu.Lock()
	b, _ := json.Marshal(l.job.rep)
	l.job.rec.Report = string(b)
	rec := *l.job.rec
	l.job.mu.Unlock()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := l.s.store.UpdateMigration(sctx, &rec); err != nil {
		l.s.log.Warn("store software change", "server", l.v.ID, "err", err)
	}
	l.job.mu.Lock()
	l.job.rec.FinishedAt = rec.FinishedAt
	l.job.mu.Unlock()
}
