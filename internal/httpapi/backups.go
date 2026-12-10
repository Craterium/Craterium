package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/schedule"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/s3"
)

const (
	maxSchedulesPerServer = 50
	maxPayload            = 4 << 10
	maxBackupNote         = 200
)

// SetBackups wires the backup service and the scheduler (servers on every node).
func (s *Server) SetBackups(bk *backup.Service, sched *schedule.Scheduler) {
	s.bk, s.sched = bk, sched
}

// backupServer loads {id} and checks that backups are available for it.
func (s *Server) backupServer(w http.ResponseWriter, r *http.Request) *store.Server {
	v := s.loadServer(w, r)
	if v == nil {
		return nil
	}
	if s.bk == nil {
		problem(w, http.StatusConflict, "Backups are not available on this panel.")
		return nil
	}
	return v
}

// ---- backups ----

type backupView struct {
	*store.Backup
	// Storage is where the archive is: "local" (the disk of the server's node,
	// the panel host or a remote node), "s3", or both.
	Storage []string `json:"storage"`
}

func viewBackup(b *store.Backup) backupView {
	st := []string{}
	if b.File != "" {
		st = append(st, "local")
	}
	if b.RemoteKey != "" {
		st = append(st, "s3")
	}
	return backupView{Backup: b, Storage: st}
}

func (s *Server) listBackups(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	list, err := s.store.Backups(r.Context(), v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ignore, err := s.store.BackupIgnore(r.Context(), v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	kv, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]backupView, 0, len(list))
	for _, b := range list {
		out = append(out, viewBackup(b))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backups":        out,
		"operation":      s.bk.Current(v.ID),
		"ignore":         ignore,
		"s3_enabled":     backup.LoadS3(kv).Enabled,
		"max_per_server": s.bk.MaxPerServer(r.Context()),
		"safety_keep":    backup.SafetyKeep,
		"max_upload":     fileops.MaxUpload,
		// where an uploaded backup would be stored: "node", "s3" (remote
		// node whose agent cannot receive it) or "" (nowhere)
		"upload_to": s.bk.UploadDestination(r.Context(), v.NodeID),
	})
}

func (s *Server) createBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Note string `json:"note"`
	}
	if r.ContentLength != 0 && !decode(w, r, &in) {
		return
	}
	var ok bool
	if in.Note, ok = checkBackupNote(w, in.Note); !ok {
		return
	}
	b, err := s.bk.Start(backup.Request{Server: v, Kind: store.BackupManual, Note: in.Note, CreatedBy: userFrom(r).ID})
	if err != nil {
		s.backupError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.created", v.ID, b.ID)
	writeJSON(w, http.StatusAccepted, viewBackup(b))
}

// checkBackupNote trims a note and refuses one that is too long or has line breaks.
func checkBackupNote(w http.ResponseWriter, note string) (string, bool) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > maxBackupNote || strings.ContainsAny(note, "\r\n") {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("The note must be one line of at most %d characters.", maxBackupNote))
		return "", false
	}
	return note, true
}

// PATCH /servers/{id}/backups/{backup}: change the note.
func (s *Server) updateBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	b := s.loadBackup(w, r, v)
	if b == nil {
		return
	}
	var in struct {
		Note *string `json:"note"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.Note == nil {
		problem(w, http.StatusUnprocessableEntity, "Nothing to change.")
		return
	}
	note, ok := checkBackupNote(w, *in.Note)
	if !ok {
		return
	}
	if note != b.Note {
		if err := s.store.SetBackupNote(r.Context(), b.ID, note); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "backup.note", v.ID, b.ID)
		b.Note = note
	}
	writeJSON(w, http.StatusOK, viewBackup(b))
}

func (s *Server) backupError(w http.ResponseWriter, r *http.Request, err error) {
	var refusal backup.Refusal
	var se *s3.Error
	switch {
	case errors.Is(err, backup.ErrBusy), errors.Is(err, backup.ErrLimit), errors.As(err, &refusal),
		errors.Is(err, nodes.ErrOffline):
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
	case errors.As(err, &se):
		problem(w, http.StatusBadGateway, capitalize(err.Error())+".")
	default:
		s.internal(w, r, err)
	}
}

// loadBackup loads {backup} and checks it belongs to server v.
func (s *Server) loadBackup(w http.ResponseWriter, r *http.Request, v *store.Server) *store.Backup {
	b, err := s.store.Backup(r.Context(), chi.URLParam(r, "backup"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && b.ServerID != v.ID) {
		problem(w, http.StatusNotFound, "Backup not found.")
		return nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil
	}
	return b
}

func (s *Server) deleteBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	b := s.loadBackup(w, r, v)
	if b == nil {
		return
	}
	if err := s.bk.Delete(r.Context(), b); err != nil {
		s.backupError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.deleted", v.ID, b.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) downloadBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	b := s.loadBackup(w, r, v)
	if b == nil {
		return
	}
	// a backup holds every file of the server, secrets included
	if !s.canSecrets(r, v) {
		problem(w, http.StatusForbidden, "A backup holds every file of the server, including passwords and keys. Downloading one needs the Secrets right on this server.")
		return
	}
	if b.Status != store.BackupDone {
		problem(w, http.StatusConflict, "Only finished backups can be downloaded.")
		return
	}
	rc, size, err := s.bk.Open(r.Context(), b)
	if err != nil {
		s.backupError(w, r, err)
		return
	}
	defer rc.Close()
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.downloaded", v.ID, b.ID)
	name := fileSafe(v.Name) + "-" + b.CreatedAt.UTC().Format("20060102-150405") + ".tar.zst"
	w.Header().Set("Content-Type", "application/zstd")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if f, ok := rc.(*os.File); ok {
		http.ServeContent(w, r, "", b.CreatedAt, f)
		return
	}
	if size < 0 && b.File != "" {
		size = b.Size // streamed from a remote node; the recorded size is the file's
	}
	if size >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	if _, err := io.Copy(w, rc); err != nil {
		// headers are gone; the client sees a truncated file
		s.log.Warn("backup download failed", "server", v.ID, "backup", b.ID, "err", err)
	}
}

// fileSafe turns a server name into a download file name.
func fileSafe(name string) string {
	var sb strings.Builder
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			sb.WriteRune(c)
		default:
			sb.WriteByte('-')
		}
	}
	if out := strings.Trim(sb.String(), "-."); out != "" {
		return out
	}
	return "server"
}

func (s *Server) restoreBackup(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	b := s.loadBackup(w, r, v)
	if b == nil {
		return
	}
	if err := s.bk.StartRestoreThen(v, b, userFrom(r).ID, s.afterRestore(v, b, userFrom(r).ID)); err != nil {
		s.backupError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.restore", v.ID, b.ID)
	writeJSON(w, http.StatusAccepted, map[string]any{"operation": s.bk.Current(v.ID), "safety_note": backup.SafetyNote(b)})
}

func (s *Server) putBackupOptions(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Ignore string `json:"ignore"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Ignore = strings.TrimSpace(strings.ReplaceAll(in.Ignore, "\r\n", "\n"))
	if _, err := backupfs.ParseIgnore(in.Ignore); err != nil {
		problem(w, http.StatusUnprocessableEntity, "Ignore list: "+err.Error()+".")
		return
	}
	if err := s.store.SetBackupIgnore(r.Context(), v.ID, in.Ignore); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.options", v.ID, "")
	writeJSON(w, http.StatusOK, map[string]any{"ignore": in.Ignore})
}

// ---- schedules ----

type scheduleInput struct {
	Name        *string `json:"name"`
	Kind        *string `json:"kind"`
	Cron        *string `json:"cron"`
	Payload     *string `json:"payload"`
	WarnSeconds *int    `json:"warn_seconds"`
	Keep        *int    `json:"keep"`
	Enabled     *bool   `json:"enabled"`
}

// apply validates in and copies it onto v; it returns a message for the user.
func (in scheduleInput) apply(v *store.Schedule) string {
	if in.Name != nil {
		v.Name = strings.TrimSpace(*in.Name)
	}
	if in.Kind != nil {
		v.Kind = *in.Kind
	}
	if in.Cron != nil {
		v.Cron = strings.Join(strings.Fields(*in.Cron), " ")
	}
	if in.Payload != nil {
		v.Payload = strings.TrimSpace(strings.ReplaceAll(*in.Payload, "\r\n", "\n"))
	}
	if in.WarnSeconds != nil {
		v.WarnSeconds = *in.WarnSeconds
	}
	if in.Keep != nil {
		v.Keep = *in.Keep
	}
	if in.Enabled != nil {
		v.Enabled = *in.Enabled
	}
	if utf8.RuneCountInString(v.Name) > 48 || strings.ContainsAny(v.Name, "\r\n") {
		return "The name must be one line of at most 48 characters."
	}
	switch v.Kind {
	case store.ScheduleBackup, store.ScheduleRestart, store.ScheduleCommand:
	default:
		return "Kind must be backup, restart or command."
	}
	if _, err := schedule.Parse(v.Cron); err != nil {
		return "Cron: " + err.Error() + "."
	}
	if v.Kind == store.ScheduleCommand {
		if len(v.Payload) > maxPayload {
			return fmt.Sprintf("Commands may be at most %d KB.", maxPayload>>10)
		}
		if len(schedule.Commands(v.Payload)) == 0 {
			return "Enter at least one console command."
		}
	} else {
		v.Payload = ""
	}
	if v.Kind != store.ScheduleRestart {
		v.WarnSeconds = 0
	}
	if v.WarnSeconds < 0 || v.WarnSeconds > schedule.MaxWarnSeconds {
		return fmt.Sprintf("The restart warning must be 0 to %d seconds.", schedule.MaxWarnSeconds)
	}
	if v.Kind != store.ScheduleBackup {
		v.Keep = 0
	}
	if v.Keep < 0 || v.Keep > 1000 {
		return "Keep must be 0 (no limit) to 1000 backups."
	}
	return ""
}

func (s *Server) listSchedules(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	list, err := s.store.Schedules(r.Context(), v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"schedules": list, "timezone": schedule.ZoneName(s.sched.Location())})
}

func (s *Server) createSchedule(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	var in scheduleInput
	if !decode(w, r, &in) {
		return
	}
	sc := &store.Schedule{ServerID: v.ID, Enabled: true}
	if msg := in.apply(sc); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if list, err := s.store.Schedules(r.Context(), v.ID); err != nil {
		s.internal(w, r, err)
		return
	} else if len(list) >= maxSchedulesPerServer {
		problem(w, http.StatusConflict, fmt.Sprintf("A server can have at most %d schedules.", maxSchedulesPerServer))
		return
	}
	if err := s.sched.Plan(sc); err != nil {
		problem(w, http.StatusUnprocessableEntity, "Cron: "+err.Error()+".")
		return
	}
	if err := s.store.CreateSchedule(r.Context(), sc); err != nil {
		s.internal(w, r, err)
		return
	}
	s.sched.Changed()
	s.store.Audit(r.Context(), userFrom(r).ID, "schedule.created", v.ID, sc.ID)
	writeJSON(w, http.StatusCreated, sc)
}

func (s *Server) loadSchedule(w http.ResponseWriter, r *http.Request, v *store.Server) *store.Schedule {
	sc, err := s.store.Schedule(r.Context(), chi.URLParam(r, "schedule"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && sc.ServerID != v.ID) {
		problem(w, http.StatusNotFound, "Schedule not found.")
		return nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil
	}
	return sc
}

func (s *Server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	sc := s.loadSchedule(w, r, v)
	if sc == nil {
		return
	}
	var in scheduleInput
	if !decode(w, r, &in) {
		return
	}
	oldCron, wasEnabled := sc.Cron, sc.Enabled
	if msg := in.apply(sc); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	// keep the planned run unless the timing changed
	if sc.Cron != oldCron || sc.Enabled != wasEnabled || sc.NextRun == nil {
		if err := s.sched.Plan(sc); err != nil {
			problem(w, http.StatusUnprocessableEntity, "Cron: "+err.Error()+".")
			return
		}
	}
	if err := s.store.UpdateSchedule(r.Context(), sc); err != nil {
		s.internal(w, r, err)
		return
	}
	s.sched.Changed()
	s.store.Audit(r.Context(), userFrom(r).ID, "schedule.updated", v.ID, sc.ID)
	writeJSON(w, http.StatusOK, sc)
}

func (s *Server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	sc := s.loadSchedule(w, r, v)
	if sc == nil {
		return
	}
	if err := s.store.DeleteSchedule(r.Context(), sc.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	s.sched.Changed()
	s.store.Audit(r.Context(), userFrom(r).ID, "schedule.deleted", v.ID, sc.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) runSchedule(w http.ResponseWriter, r *http.Request) {
	v := s.backupServer(w, r)
	if v == nil {
		return
	}
	sc := s.loadSchedule(w, r, v)
	if sc == nil {
		return
	}
	if err := s.sched.RunNow(sc); err != nil {
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "schedule.run", v.ID, sc.ID)
	w.WriteHeader(http.StatusAccepted)
}

// previewCron shows when an expression runs next, for the schedule editor.
func (s *Server) previewCron(w http.ResponseWriter, r *http.Request) {
	if s.sched == nil {
		problem(w, http.StatusConflict, "Schedules are not available on this panel.")
		return
	}
	e, err := schedule.Parse(r.URL.Query().Get("cron"))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": capitalize(err.Error()) + "."})
		return
	}
	loc := s.sched.Location()
	next := []time.Time{}
	t := time.Now().In(loc)
	for range 3 {
		if t = e.Next(t); t.IsZero() {
			break
		}
		next = append(next, t)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "next": next, "timezone": schedule.ZoneName(loc)})
}

// ---- settings: limits, time zone, S3 ----

func (s *Server) getBackupSettings(w http.ResponseWriter, r *http.Request) {
	kv, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	c := backup.LoadS3(kv)
	max, _ := strconv.Atoi(kv[store.SettingBackupMax])
	writeJSON(w, http.StatusOK, map[string]any{
		"max_per_server": max,
		"timezone":       kv[store.SettingScheduleTZ],
		"host_timezone":  schedule.ZoneName(time.Local),
		"s3": map[string]any{
			"enabled":    c.Enabled,
			"endpoint":   c.Config.Endpoint,
			"region":     c.Config.Region,
			"bucket":     c.Config.Bucket,
			"prefix":     c.Prefix,
			"access_key": c.Config.AccessKey,
			"secret_set": c.Config.SecretKey != "",
			"path_style": c.Config.PathStyle,
			"keep_local": c.KeepLocal,
		},
	})
}

type s3Input struct {
	Enabled   bool   `json:"enabled"`
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"` // "" keeps the stored secret
	PathStyle bool   `json:"path_style"`
	KeepLocal bool   `json:"keep_local"`
}

// settings checks the input, fills in the stored secret, and returns the
// key-value pairs to store plus a ready client (nil when the target is incomplete
// and not enabled).
func (in *s3Input) settings(stored map[string]string) (map[string]string, *s3.Client, string) {
	in.Endpoint = strings.TrimRight(strings.TrimSpace(in.Endpoint), "/")
	in.Region = strings.TrimSpace(in.Region)
	in.Bucket = strings.TrimSpace(in.Bucket)
	in.AccessKey = strings.TrimSpace(in.AccessKey)
	in.Prefix = strings.Trim(strings.TrimSpace(in.Prefix), "/")
	if in.SecretKey == "" {
		in.SecretKey = stored[store.SettingS3SecretKey]
	}
	if len(in.Prefix) > 200 || strings.Contains("/"+in.Prefix+"/", "/../") || strings.ContainsAny(in.Prefix, "\\\x00") {
		return nil, nil, "Path prefix: at most 200 characters, no .. segments."
	}
	if len(in.Region) > 64 || len(in.Endpoint) > 512 || len(in.AccessKey) > 256 || len(in.SecretKey) > 512 {
		return nil, nil, "One of the S3 values is too long."
	}
	c, err := s3.New(s3.Config{Endpoint: in.Endpoint, Region: in.Region, Bucket: in.Bucket,
		AccessKey: in.AccessKey, SecretKey: in.SecretKey, PathStyle: in.PathStyle})
	if err != nil && in.Enabled {
		return nil, nil, "S3: " + capitalize(err.Error()) + "."
	}
	kv := map[string]string{
		store.SettingS3Enabled:   strconv.FormatBool(in.Enabled),
		store.SettingS3Endpoint:  in.Endpoint,
		store.SettingS3Region:    in.Region,
		store.SettingS3Bucket:    in.Bucket,
		store.SettingS3Prefix:    in.Prefix,
		store.SettingS3AccessKey: in.AccessKey,
		store.SettingS3SecretKey: in.SecretKey,
		store.SettingS3PathStyle: strconv.FormatBool(in.PathStyle),
		store.SettingS3KeepLocal: strconv.FormatBool(in.KeepLocal),
	}
	return kv, c, ""
}

func (s *Server) putBackupSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		MaxPerServer *int     `json:"max_per_server"`
		Timezone     *string  `json:"timezone"`
		S3           *s3Input `json:"s3"`
	}
	if !decode(w, r, &in) {
		return
	}
	stored, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	kv := map[string]string{}
	if in.MaxPerServer != nil {
		if *in.MaxPerServer < 0 || *in.MaxPerServer > 10000 {
			problem(w, http.StatusUnprocessableEntity, "The backup limit must be 0 (no limit) to 10000.")
			return
		}
		kv[store.SettingBackupMax] = strconv.Itoa(*in.MaxPerServer)
	}
	var loc *time.Location
	if in.Timezone != nil {
		tz := strings.TrimSpace(*in.Timezone)
		if loc, err = schedule.LoadLocation(tz); err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		kv[store.SettingScheduleTZ] = tz
	}
	if in.S3 != nil {
		s3kv, _, msg := in.S3.settings(stored)
		if msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		for k, v := range s3kv {
			kv[k] = v
		}
	}
	if err := s.store.SetSettings(r.Context(), kv); err != nil {
		s.internal(w, r, err)
		return
	}
	if loc != nil && s.sched != nil {
		if err := s.sched.SetLocation(r.Context(), loc); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	keys := sortedKeys(kv)
	for i, k := range keys {
		if k == store.SettingS3SecretKey {
			keys[i] = k + "(redacted)"
		}
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.backups", "", strings.Join(keys, ","))
	s.getBackupSettings(w, r)
}

// testS3 writes, reads and deletes a small object with the given (unsaved) target.
func (s *Server) testS3(w http.ResponseWriter, r *http.Request) {
	var in s3Input
	if !decode(w, r, &in) {
		return
	}
	stored, err := s.store.Settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	in.Enabled = true // validate as if it were on
	_, c, msg := in.settings(stored)
	if msg != "" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": msg})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	start := time.Now()
	if err := c.Test(ctx, in.Prefix); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": capitalize(err.Error()) + "."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "latency_ms": time.Since(start).Milliseconds()})
}
