// Package serverrt runs Minecraft servers as native Java processes on the panel host
// (the "local" node). The agent will reuse the same logic on remote nodes.
//
// Servers outlive the panel: output goes to <data>/run/<id>/console.log, commands
// go through a FIFO (Unix), and a pidfile lets a restarted panel reconnect.
package serverrt

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"context"
	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
)

type State string

const (
	StateInstalling State = "installing"
	StateFailed     State = "install_failed"
	StateStopped    State = "stopped"
	StateStarting   State = "starting"
	StateRunning    State = "running"
	StateStopping   State = "stopping"
	StateCrashed    State = "crashed"
	// StateUnknown: the server's node is offline, so its state is not known.
	StateUnknown State = "unknown"
)

// Event is pushed to console subscribers.
type Event struct {
	Type    string        `json:"type"` // line, state, install, progress
	Line    string        `json:"line,omitempty"`
	State   State         `json:"state,omitempty"`
	Install []InstallStep `json:"install,omitempty"`
	// Progress is set with progress events: how far a long job outside the
	// install steps is (an image pull before a start); a progress event
	// without it means the job ended. Panels before it ignore these events.
	Progress *progress.Progress `json:"progress,omitempty"`
}

// InstallStep is one row of the install progress screen.
type InstallStep struct {
	ID       string  `json:"id"`
	Label    string  `json:"label"`
	Status   string  `json:"status"` // pending, active, done, failed, skipped
	Detail   string  `json:"detail,omitempty"`
	Progress float64 `json:"progress"` // 0-1 while active with known size, else -1
	// Done, Total (0 = unknown), Unit and Rate (per second) while a step
	// with a measurable job runs, for bytes and an ETA.
	Done  int64   `json:"done,omitempty"`
	Total int64   `json:"total,omitempty"`
	Unit  string  `json:"unit,omitempty"`
	Rate  float64 `json:"rate,omitempty"`
}

// Snapshot is what a new console subscriber gets first.
type Snapshot struct {
	History []string      `json:"history"`
	State   State         `json:"state"`
	Install []InstallStep `json:"install,omitempty"`
	// Progress is the job running outside the install steps, if any.
	Progress *progress.Progress `json:"progress,omitempty"`
}

const (
	historyLines = 2000
	stopTimeout  = 60 * time.Second
)

var (
	ErrRunning    = errors.New("the server is already running")
	ErrNotRunning = errors.New("the server is not running")
	ErrBusy       = errors.New("the server is busy installing or stopping, try again in a moment")
)

type Manager struct {
	st     Store
	api    *craterapi.Client
	log    *slog.Logger
	dir    string // base folder: <data>/servers
	runDir string // <data>/run, the panel's own per-server state (0700)
	javas  []protocol.JavaRuntime
	apiURL func(context.Context) string

	mu          sync.Mutex
	insts       map[string]*instance
	behindProxy bool                      // see SetBehindProxy
	listen      func(id string, ev Event) // see SetListener

	docker        *dockerapi.Client // nil: no Docker runtime on this node
	dockerHost    DockerHost        // see DetectDockerHost
	dockerPending bool              // see dockerwait.go

	reserved func(port int, proto string) string // see SetReservedPorts
	forwards sync.Map                            // "8100/tcp" → id of the server it is forwarded to

	// the memory guard (memguard.go); memMu is taken before mu and never under it
	memMu      sync.Mutex
	memReserve int
	memClaims  map[string]memClaim
	memFree    func() (uint64, error)

	usageMu   sync.Mutex
	usagePrev map[string]cpuMark // see SampleUsage

	// beforeStart runs before every start (SetBeforeStart), under mu
	beforeStart func(ctx context.Context, s *Server) error
	// image refreshes (imagefresh.go)
	imageMaxAge    time.Duration // under mu
	imageDelay     time.Duration // see imageRefreshDelay
	images         imageState
	now            func() time.Time           // tests
	imageRefreshed func(done <-chan struct{}) // tests: a background pull started
}

// SetDocker enables the Docker runtime. h says how the Docker host sees the
// panel (all empty when the panel does not run in a container).
func (m *Manager) SetDocker(c *dockerapi.Client, h DockerHost) {
	m.mu.Lock()
	m.docker, m.dockerHost = c, h
	m.mu.Unlock()
}

type instance struct {
	id        string
	listen    func(id string, ev Event) // Manager.SetListener, fixed when the instance is made
	mu        sync.Mutex
	state     State
	startedAt time.Time
	history   []string
	subs      map[chan Event]struct{}
	install   []InstallStep
	task      *progress.Progress // see setTask

	stdin     io.WriteCloser // nil when commands cannot be sent
	kill      func() error   // ends the server at once; nil when it is not running
	pid       int            // native only
	container string         // Docker only: the container's id while it runs
	heapMB    int            // the -Xmx of the running process, for Usage
	done      chan struct{}  // closed when the process exits
	stopping  bool
	stopCmd   string     // "stop" for game servers, "end" for proxies
	adopted   bool       // started by an earlier panel process
	held      string     // why Start is refused for now (see Hold); "" = not held
	probe     *tickProbe // a Probe waiting for its answer (see tick.go)

	proxyProtocol bool   // expects a PROXY v2 header (see ProxyProtocol)
	containerIP   string // Docker: the container's address on the panel's network (see BackendAddr)
}

// New creates a manager. apiURL returns the Craterium API currently configured.
func New(st Store, api *craterapi.Client, log *slog.Logger, dataDir string, javas []protocol.JavaRuntime, apiURL func(context.Context) string) *Manager {
	m := &Manager{
		st: st, api: api, log: log, dir: filepath.Join(dataDir, "servers"), runDir: filepath.Join(dataDir, "run"),
		javas: javas, apiURL: apiURL,
		insts:       map[string]*instance{},
		imageMaxAge: DefaultImageMaxAge, imageDelay: imageRefreshDelay,
		memReserve: DefaultMemoryReserveMB, memClaims: map[string]memClaim{}, memFree: hostMemFree,
	}
	if err := os.MkdirAll(m.runDir, 0o700); err == nil {
		_ = os.Chmod(m.runDir, 0o700)
	}
	return m
}

// Dir is the folder holding a server's files.
func (m *Manager) Dir(id string) string { return filepath.Join(m.dir, id) }

// meta is Craterium's own folder for a server: console log, pidfile, stdin FIFO.
// It is outside the server folder on purpose: the server (a plugin, or anything
// in its container) can write there, and would replace these files with
// symlinks to make the panel write or read files elsewhere on the host.
func (m *Manager) meta(id string) string { return filepath.Join(m.runDir, id) }

func (m *Manager) inst(id string) *instance {
	m.mu.Lock()
	defer m.mu.Unlock()
	i, ok := m.insts[id]
	if !ok {
		i = &instance{id: id, listen: m.listen, state: StateStopped, subs: map[chan Event]struct{}{}}
		m.insts[id] = i
	}
	return i
}

// Status returns the current state and when the process started.
func (m *Manager) Status(id string) (State, time.Time) {
	i := m.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state, i.startedAt
}

// Subscribe returns the current snapshot and a channel of new events. Call cancel when done.
func (m *Manager) Subscribe(id string) (snap Snapshot, ch <-chan Event, cancel func()) {
	i := m.inst(id)
	c := make(chan Event, 512)
	i.mu.Lock()
	snap = Snapshot{History: append([]string(nil), i.history...), State: i.state, Install: append([]InstallStep(nil), i.install...)}
	if i.task != nil {
		t := *i.task
		snap.Progress = &t
	}
	i.subs[c] = struct{}{}
	i.mu.Unlock()
	return snap, c, func() {
		i.mu.Lock()
		delete(i.subs, c)
		i.mu.Unlock()
	}
}

// SetListener gets every event of every server, in order (the agent forwards
// them to the panel). It is called with the server's lock held: it must not
// call back into the Manager, and it should not block for long. Set it before
// Restore.
func (m *Manager) SetListener(f func(id string, ev Event)) {
	m.mu.Lock()
	m.listen = f
	m.mu.Unlock()
}

// emit must be called with i.mu held.
func (i *instance) emit(ev Event) {
	if i.listen != nil {
		i.listen(i.id, ev)
	}
	if ev.Type == "line" {
		i.history = append(i.history, ev.Line)
		if len(i.history) > historyLines {
			i.history = i.history[len(i.history)-historyLines:]
		}
	}
	for c := range i.subs {
		select {
		case c <- ev:
		default: // slow subscriber: drop rather than block the server
		}
	}
}

func (i *instance) line(s string) {
	i.mu.Lock()
	if p := i.probe; p != nil {
		// a probe's answer stays out of the console
		if mine, done := p.take(s); mine {
			if done {
				p.finish()
			}
			i.mu.Unlock()
			return
		}
	}
	i.emit(Event{Type: "line", Line: s})
	i.mu.Unlock()
}

// note prints a panel message into the console, colored so it stands out.
func (i *instance) note(format string, a ...any) {
	i.line("\x1b[38;2;155;209;75m[craterium]\x1b[0m " + fmt.Sprintf(format, a...))
}

// setStateQuiet sets the state without an event (Restore, before anyone
// subscribed); Status may read it at the same time.
func (i *instance) setStateQuiet(s State) {
	i.mu.Lock()
	i.state = s
	i.mu.Unlock()
}

func (i *instance) setState(s State) {
	i.mu.Lock()
	i.state = s
	i.emit(Event{Type: "state", State: s})
	i.mu.Unlock()
}

// ---- install steps ----

func (i *instance) resetSteps(steps []InstallStep) {
	i.mu.Lock()
	i.install = steps
	i.emit(Event{Type: "install", Install: append([]InstallStep(nil), steps...)})
	i.mu.Unlock()
}

func (i *instance) step(id, status, detail string, fraction float64) {
	i.mu.Lock()
	for k := range i.install {
		if i.install[k].ID == id {
			i.install[k].Status = status
			if detail != "" || status != "active" {
				i.install[k].Detail = detail
			}
			i.install[k].Progress = fraction
			if status != "active" || fraction < 0 {
				i.install[k].Done, i.install[k].Total, i.install[k].Unit, i.install[k].Rate = 0, 0, "", 0
			}
		}
	}
	i.emit(Event{Type: "install", Install: append([]InstallStep(nil), i.install...)})
	i.mu.Unlock()
}

// stepProgress shows a measured job on an active step.
func (i *instance) stepProgress(id, detail string, p progress.Progress) {
	i.mu.Lock()
	for k := range i.install {
		if i.install[k].ID == id {
			st := &i.install[k]
			st.Status = "active"
			if detail != "" {
				st.Detail = detail
			}
			st.Progress = p.Fraction()
			st.Done, st.Total, st.Unit, st.Rate = p.Done, p.Total, p.Unit, p.Rate
		}
	}
	i.emit(Event{Type: "install", Install: append([]InstallStep(nil), i.install...)})
	i.mu.Unlock()
}

// setTask shows how far a job outside the install steps is (nil: it ended).
func (i *instance) setTask(p *progress.Progress) {
	i.mu.Lock()
	if p == nil && i.task == nil {
		i.mu.Unlock()
		return
	}
	i.task = p
	ev := Event{Type: "progress"}
	if p != nil {
		c := *p
		ev.Progress = &c
	}
	i.emit(ev)
	i.mu.Unlock()
}

// Shutdown is called when the panel exits. With keepRunning the servers stay up and
// the next panel process reconnects; otherwise they are stopped gracefully.
func (m *Manager) Shutdown(keepRunning bool) {
	if keepRunning {
		return
	}
	m.mu.Lock()
	ids := make([]string, 0, len(m.insts))
	for id := range m.insts {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	var wg sync.WaitGroup
	for _, id := range ids {
		if st, _ := m.Status(id); st == StateRunning || st == StateStarting {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_ = m.Stop(id)
				m.wait(id, stopTimeout)
			}()
		}
	}
	wg.Wait()
}

// Restore sets states after a panel start and reconnects to servers that kept running.
func (m *Manager) Restore(servers []*Server) {
	for _, s := range servers {
		i := m.inst(s.ID)
		switch s.InstallState {
		case InstallInstalled:
			i.setStateQuiet(StateStopped)
			m.migrateLegacyMeta(s.ID)
			m.adopt(s, i)
		case InstallFailed:
			i.setStateQuiet(StateFailed)
		default:
			// an install was interrupted by a restart
			i.setStateQuiet(StateFailed)
			_ = m.st.SetInstallResult(context.Background(), s.ID, InstallFailed, "The install was interrupted by a panel restart. Reinstall to try again.",
				s.MCVersion, s.Build, s.JavaMajor, s.Launch)
		}
	}
}
