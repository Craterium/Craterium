// Package updater keeps the panel (and, through the agent connection, the
// agents) up to date: it checks GitHub for new releases every few hours and,
// when an admin clicks Update, installs the verified release (pkg/selfupdate)
// and restarts the panel. Nothing is installed without that click.
package updater

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/selfupdate"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// SettingPrerelease: also offer release candidates ("1"/"0").
const SettingPrerelease = "update_prerelease"

const checkEvery = 6 * time.Hour

// Status is what the Settings page shows.
type Status struct {
	Current    string              `json:"current"`
	Latest     *selfupdate.Release `json:"latest"` // nil: up to date (or not checked)
	CheckedAt  *time.Time          `json:"checked_at"`
	CheckError string              `json:"check_error,omitempty"`
	Prerelease bool                `json:"prerelease"`
	Mode       string              `json:"mode"`
	Blocked    string              `json:"blocked,omitempty"` // why the panel cannot update itself
	// State of an update: idle, updating, restarting, failed.
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

type Updater struct {
	st      *store.Store
	log     *slog.Logger
	src     *selfupdate.Source
	self    *selfupdate.Self // under mu; see me
	socket  string
	version string

	// restart gets the path of the new binary; main shuts down and re-execs it
	restart chan string

	agents Agents

	// Notify gets update.available, once per version (nil: none).
	Notify *notify.Bus

	mu         sync.Mutex
	status     Status
	agentCache map[string]AgentStatus // by node id: the last answer of each agent
}

// New prepares an updater. socket is the Docker socket the panel would use.
func New(st *store.Store, log *slog.Logger, version, socket string) *Updater {
	src := &selfupdate.Source{Repo: "Craterium/Craterium", Project: "craterium"}
	// a fork or a mirror: its own release API and signing keys (whoever can set
	// the panel's environment controls the panel anyway)
	src.API = os.Getenv("CRATERIUM_UPDATE_API")
	if v := os.Getenv("CRATERIUM_UPDATE_KEYS"); v != "" {
		src.Keys = append(append([]string(nil), selfupdate.TrustedKeys...), strings.Split(v, ",")...)
	}
	self := selfupdate.NewSelf(src, version, serverrt.SelfContainer(), socket)
	return &Updater{
		st: st, log: log, version: version, src: src, self: self, socket: socket,
		restart: make(chan string, 1), agentCache: map[string]AgentStatus{},
		status: Status{Current: version, State: "idle", Mode: self.Mode, Blocked: self.Blocked},
	}
}

func (u *Updater) me() *selfupdate.Self {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.self
}

// Redetect looks again at how the panel can be updated: a panel in a container
// needs Docker for it, which may answer only after the panel started.
func (u *Updater) Redetect(ctx context.Context) {
	self := selfupdate.NewSelf(u.src, u.version, serverrt.SelfContainer(), u.socket)
	u.mu.Lock()
	u.self, u.status.Mode, u.status.Blocked = self, self.Mode, self.Blocked
	u.mu.Unlock()
	u.helperResult(ctx)
}

// Restart is where main waits for "re-exec this binary".
func (u *Updater) Restart() <-chan string { return u.restart }

// Run checks for updates now and every few hours until ctx ends.
func (u *Updater) Run(ctx context.Context) {
	u.helperResult(ctx)
	t := time.NewTimer(10 * time.Second)
	defer t.Stop()
	// a successful update's helper is still at work when the new panel
	// starts; it is cleared up a little later
	cleanup := time.NewTimer(5 * time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			u.helperResult(ctx)
		case <-t.C:
			u.helperResult(ctx)
			_ = u.Check(ctx)
			u.notifyAgents(ctx)
			t.Reset(checkEvery)
		}
	}
}

// helperResult shows the error of an update whose helper put the old
// container back (Docker): this process is that old container.
func (u *Updater) helperResult(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	why := u.me().FailedUpdate(cctx)
	if why == "" {
		return
	}
	u.mu.Lock()
	u.status.State, u.status.Error = "failed", "the new version did not start, so the panel went back to "+u.version+": "+why
	u.mu.Unlock()
	u.log.Error("the last update failed and was rolled back", "err", why)
}

func (u *Updater) prerelease(ctx context.Context) bool {
	kv, err := u.st.Settings(ctx)
	if err != nil {
		return false
	}
	b, _ := strconv.ParseBool(kv[SettingPrerelease])
	return b
}

// Check asks GitHub for a newer release.
func (u *Updater) Check(ctx context.Context) error {
	pre := u.prerelease(ctx)
	cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	rel, err := u.src.Latest(cctx, u.version, pre)
	now := time.Now().UTC()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.status.CheckedAt, u.status.Prerelease = &now, pre
	if err != nil {
		u.status.CheckError = "Could not check for updates: " + err.Error()
		u.log.Warn("update check failed", "err", err)
		return err
	}
	u.status.CheckError, u.status.Latest = "", rel
	if rel != nil {
		u.log.Info("update available", "current", u.version, "latest", rel.Version)
		u.Notify.Publish(notify.Event{Type: notify.UpdateAvailable, Subject: "Craterium " + rel.Version, Key: "panel:" + rel.Version, Once: true,
			Message: "Craterium " + rel.Version + " is available; this panel runs " + u.version + ". Update in Settings, Updates."})
	}
	return nil
}

// notifyAgents asks the agents for their newest release (with notifications
// on only) and publishes one event per agent and version.
func (u *Updater) notifyAgents(ctx context.Context) {
	if u.Notify == nil || u.agents == nil {
		return
	}
	list, err := u.AgentStatus(ctx, true, false)
	if err != nil {
		return
	}
	for _, a := range list {
		if a.Latest == "" || strings.TrimPrefix(a.Latest, "v") == strings.TrimPrefix(a.Version, "v") {
			continue
		}
		u.Notify.Publish(notify.Event{Type: notify.UpdateAvailable, NodeID: a.NodeID, Subject: "agent " + a.Latest + " on " + a.Name,
			Key: "agent:" + a.NodeID + ":" + a.Latest, Once: true,
			Message: "Craterium Agent " + a.Latest + " is available for node " + a.Name + " (it runs " + a.Version + "). Update in Settings, Updates."})
	}
}

// Status is a copy of the current status.
func (u *Updater) Status(ctx context.Context) Status {
	pre := u.prerelease(ctx)
	u.mu.Lock()
	defer u.mu.Unlock()
	s := u.status
	s.Prerelease = pre
	return s
}

func (u *Updater) fail(err error) error {
	u.mu.Lock()
	u.status.State, u.status.Error = "failed", err.Error()
	u.mu.Unlock()
	u.log.Error("update failed", "err", err)
	return err
}

// ErrBusy: an update is already running.
var ErrBusy = errors.New("an update is already running")

// Apply installs the latest release. In binary mode the panel restarts once
// the new binary is in place; in Docker mode the helper container stops the
// panel and starts the new one. Game servers keep running in both.
func (u *Updater) Apply(ctx context.Context) error {
	u.mu.Lock()
	if u.status.State == "updating" || u.status.State == "restarting" {
		u.mu.Unlock()
		return ErrBusy
	}
	if u.status.Mode == selfupdate.ModeNone {
		u.mu.Unlock()
		return errors.New(u.status.Blocked)
	}
	rel := u.status.Latest
	if rel == nil {
		u.mu.Unlock()
		return errors.New("there is no update to install; check again first")
	}
	u.status.State, u.status.Error = "updating", ""
	u.mu.Unlock()

	u.log.Info("installing update", "from", u.version, "to", rel.Version, "mode", u.me().Mode)
	exe, err := u.me().Install(ctx, rel)
	if err != nil {
		return u.fail(err)
	}
	u.mu.Lock()
	u.status.State = "restarting"
	u.mu.Unlock()
	if exe != "" {
		u.log.Info("update installed, restarting", "version", rel.Version)
		u.restart <- exe
	}
	return nil
}

// ---- agents ----

// AgentStatus is one remote node's agent on the Settings page.
type AgentStatus struct {
	NodeID  string `json:"node_id"`
	Name    string `json:"name"`
	Online  bool   `json:"online"`
	Version string `json:"version"`
	Latest  string `json:"latest,omitempty"`
	Mode    string `json:"mode,omitempty"`
	Blocked string `json:"blocked,omitempty"`
	Error   string `json:"error,omitempty"`
	Started bool   `json:"started,omitempty"` // an update is on its way
}

// Agents are the remote nodes the updater talks to.
type Agents interface {
	Online(nodeID string) (bool, time.Time)
	Update(ctx context.Context, nodeID string, in nodeapi.AgentUpdate) (nodeapi.AgentUpdateResult, error)
}

// SetAgents enables agent updates.
func (u *Updater) SetAgents(a Agents) { u.agents = a }

// AgentStatus lists the agents. With check (or for nodes not asked yet), it
// asks each online agent for its newest release; with install, online agents
// that are behind install it.
func (u *Updater) AgentStatus(ctx context.Context, check, install bool) ([]AgentStatus, error) {
	nodes, err := u.st.Nodes(ctx)
	if err != nil {
		return nil, err
	}
	pre := u.prerelease(ctx)
	out := make([]AgentStatus, 0, len(nodes))
	var wg sync.WaitGroup
	var mu sync.Mutex
	for _, n := range nodes {
		if n.Local {
			continue
		}
		a := AgentStatus{NodeID: n.ID, Name: n.Name, Version: n.AgentVersion}
		if u.agents != nil {
			a.Online, _ = u.agents.Online(n.ID)
		}
		u.mu.Lock()
		cached, known := u.agentCache[n.ID]
		u.mu.Unlock()
		if known && !check && !install && cached.Version == a.Version {
			a.Latest, a.Mode, a.Blocked = cached.Latest, cached.Mode, cached.Blocked
		}
		i := len(out)
		out = append(out, a)
		if !a.Online || u.agents == nil || (known && !check && !install) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			res, err := u.agents.Update(cctx, n.ID, nodeapi.AgentUpdate{CheckOnly: !install, Prerelease: pre})
			mu.Lock()
			defer mu.Unlock()
			s := &out[i]
			if err != nil {
				s.Error = err.Error()
				return
			}
			s.Latest, s.Mode, s.Blocked, s.Started = res.Latest, res.Mode, res.Blocked, res.Started
			u.mu.Lock()
			u.agentCache[n.ID] = *s
			u.mu.Unlock()
			if res.Started {
				u.log.Info("agent update started", "node", n.Name, "to", res.Latest)
			}
		}()
	}
	wg.Wait()
	return out, nil
}
