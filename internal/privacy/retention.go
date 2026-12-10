// Package privacy holds the panel's data-protection tools: retention of the
// personal data it keeps (sign-in addresses, the audit log, Minecraft's log
// files), and exporting or erasing what servers keep about one player
// (docs/decisions.md, "Privacy (GDPR)").
package privacy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Runtime is what privacy needs of a node: file operations in a server's
// folder (nodes.Runtime has them, local and remote alike).
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	FileOp(ctx context.Context, serverID, op string, params, out any) error
	Upload(ctx context.Context, serverID, path string, r io.Reader) (int64, error)
	Download(ctx context.Context, serverID string, paths []string, w io.Writer) error
}

// Settings are the retention periods in days; 0 keeps the data.
type Settings struct {
	// SignInDays: sign-in entries of the audit log, which hold the
	// truncated address (also what "sign-in from a new address" compares).
	SignInDays int `json:"signin_days"`
	// AuditDays: every other audit log entry.
	AuditDays int `json:"audit_days"`
	// LogDays: Minecraft's rotated log files (logs/*.log.gz) on every server.
	// They hold player names, chat and often addresses.
	LogDays int `json:"log_days"`
	// KnownPlayerDays: players the proxy saw join (name, UUID, when), which
	// its bot protection lets in while under attack; counted from their
	// last join.
	KnownPlayerDays int `json:"known_player_days"`
	// SessionDays: play sessions the proxy saw (server, name, UUID, from,
	// to), shown on the player profile; counted from the session's end.
	SessionDays int `json:"session_days"`
}

// Defaults: sign-in addresses and play sessions for 90 days, known players
// for 180 days after their last join, the rest is kept until set.
var Defaults = Settings{SignInDays: 90, KnownPlayerDays: 180, SessionDays: 90}

// MaxDays bounds every period (about ten years).
const MaxDays = 3650

const settingKey = "privacy"

// Validate checks the periods.
func (s Settings) Validate() error {
	for _, d := range []int{s.SignInDays, s.AuditDays, s.LogDays, s.KnownPlayerDays, s.SessionDays} {
		if d < 0 || d > MaxDays {
			return fmt.Errorf("retention periods are 0 (keep) to %d days", MaxDays)
		}
	}
	return nil
}

// Load reads the settings (Defaults when never saved).
func Load(ctx context.Context, st *store.Store) (Settings, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	s := Defaults
	if raw := kv[settingKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			return Defaults, nil
		}
	}
	return s, nil
}

// Save stores validated settings.
func Save(ctx context.Context, st *store.Store, s Settings) error {
	if err := s.Validate(); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	return st.SetSettings(ctx, map[string]string{settingKey: string(b)})
}

// Service runs the retention purge and the player data tools.
type Service struct {
	st    *store.Store
	nodes func(nodeID string) Runtime
	log   *slog.Logger
	now   func() time.Time
}

// New makes the service; nodes returns nil for a node without a runtime.
func New(st *store.Store, nodes func(nodeID string) Runtime, log *slog.Logger) *Service {
	return &Service{st: st, nodes: nodes, log: log, now: time.Now}
}

// purgeEvery is how often Run purges.
const purgeEvery = 6 * time.Hour

// Run purges now and then every few hours until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(purgeEvery)
	defer t.Stop()
	for {
		if _, err := s.Purge(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("privacy purge", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// PurgeResult counts what one purge removed.
type PurgeResult struct {
	SignIns  int64 `json:"signins"`
	Audit    int64 `json:"audit"`
	LogFiles int   `json:"log_files"`
	// KnownPlayers: rows of players the proxy saw join.
	KnownPlayers int64 `json:"known_players"`
	// Sessions: play sessions of the player profile.
	Sessions int64 `json:"sessions"`
	// Skipped: servers whose logs could not be checked (node offline, ...)
	Skipped []string `json:"skipped"`
}

// Purge applies the retention periods once.
func (s *Service) Purge(ctx context.Context) (PurgeResult, error) {
	res := PurgeResult{Skipped: []string{}}
	set, err := Load(ctx, s.st)
	if err != nil {
		return res, err
	}
	day := 24 * time.Hour
	now := s.now()
	if set.SignInDays > 0 {
		if res.SignIns, err = s.st.PurgeAudit(ctx, now.Add(-time.Duration(set.SignInDays)*day), store.SignInActions, false); err != nil {
			return res, err
		}
	}
	if set.AuditDays > 0 {
		if res.Audit, err = s.st.PurgeAudit(ctx, now.Add(-time.Duration(set.AuditDays)*day), store.SignInActions, true); err != nil {
			return res, err
		}
		// sign-ins never outlive the rest of the log
		n, err := s.st.PurgeAudit(ctx, now.Add(-time.Duration(set.AuditDays)*day), store.SignInActions, false)
		if err != nil {
			return res, err
		}
		res.SignIns += n
	}
	if set.KnownPlayerDays > 0 {
		if res.KnownPlayers, err = s.st.PurgeKnownPlayers(ctx, now.Add(-time.Duration(set.KnownPlayerDays)*day)); err != nil {
			return res, err
		}
	}
	if set.SessionDays > 0 {
		if res.Sessions, err = s.st.PurgePlayerSessions(ctx, now.Add(-time.Duration(set.SessionDays)*day)); err != nil {
			return res, err
		}
	}
	if set.LogDays > 0 {
		servers, err := s.st.Servers(ctx)
		if err != nil {
			return res, err
		}
		cut := now.Add(-time.Duration(set.LogDays) * day)
		for _, v := range servers {
			n, err := s.purgeLogs(ctx, v, cut)
			res.LogFiles += n
			if err != nil {
				res.Skipped = append(res.Skipped, v.Name)
				if ctx.Err() == nil {
					s.log.Info("privacy: could not check old log files", "server", v.ID, "err", err)
				}
			}
		}
	}
	if res.SignIns+res.Audit+res.KnownPlayers+res.Sessions > 0 || res.LogFiles > 0 {
		s.log.Info("privacy purge", "signins", res.SignIns, "audit", res.Audit, "log_files", res.LogFiles, "known_players", res.KnownPlayers, "sessions", res.Sessions)
	}
	return res, nil
}

// LogDir is where Minecraft (and proxies) rotate their logs.
const LogDir = "logs"

// rotatedLog reports whether name is a rotated log file Minecraft (or
// Velocity, BungeeCord) wrote: never the live latest.log.
func rotatedLog(name string) bool {
	return strings.HasSuffix(name, ".log.gz") || strings.HasSuffix(name, ".log.zip")
}

func (s *Service) purgeLogs(ctx context.Context, v *store.Server, cut time.Time) (int, error) {
	rt := s.nodes(v.NodeID)
	if rt == nil {
		return 0, fmt.Errorf("node has no runtime")
	}
	var ls fileops.Listing
	if err := rt.FileOp(ctx, v.ID, fileops.OpList, fileops.PathParams{Path: LogDir}, &ls); err != nil {
		if fe := (*fileops.Error)(nil); errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
			return 0, nil
		}
		return 0, err
	}
	var old []string
	for _, e := range ls.Entries {
		if e.Type == "file" && rotatedLog(e.Name) && e.ModTime.Before(cut) {
			old = append(old, path.Join(LogDir, e.Name))
		}
	}
	if len(old) == 0 {
		return 0, nil
	}
	if err := rt.FileOp(ctx, v.ID, fileops.OpAction, fileops.ActionParams{Action: "delete", Paths: old}, nil); err != nil {
		return 0, err
	}
	return len(old), nil
}
