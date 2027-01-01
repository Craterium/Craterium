package agentlink

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	callTimeout   = 30 * time.Second
	streamTimeout = 10 * time.Second
	historyLines  = 2000
)

// Remote is the runtime of a node whose agent connects over the network. It
// mirrors the state and console of the node's servers from the agent's
// notifications, so status and console subscribers never wait on the network,
// and turns actions into calls. It outlives connections: while the agent is
// away, states read "unknown" and actions fail.
type Remote struct {
	hub    *Hub
	nodeID string
	log    *slog.Logger

	mu       sync.Mutex
	peer     *protocol.Peer
	docker   bool
	features []string // what the connected agent announced
	insts    map[string]*mirror
	watchers map[string]progress.Func // see watchProgress
	held     map[string]string        // see Hold

	free   int64     // free disk space from the last metrics sample (space.go)
	freeAt time.Time // when it was sampled
}

type mirror struct {
	mu            sync.Mutex
	state         serverrt.State
	startedAt     time.Time
	history       []string
	install       []serverrt.InstallStep
	task          *progress.Progress // the last "progress" event (an image pull)
	canCommand    bool
	proxyProtocol bool
	subs          map[chan serverrt.Event]struct{}
	onState       func(serverrt.State) // Hub.SetListeners
	onLine        func(string)         // Hub.SetLineListener
}

func (r *Remote) inst(id string) *mirror {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, ok := r.insts[id]
	if !ok {
		i = &mirror{state: serverrt.StateUnknown, subs: map[chan serverrt.Event]struct{}{}}
		r.hub.mu.RLock()
		if f := r.hub.onState; f != nil {
			node := r.nodeID
			i.onState = func(st serverrt.State) { f(node, id, st) }
		}
		if f := r.hub.onLine; f != nil {
			i.onLine = func(l string) { f(id, l) }
		}
		r.hub.mu.RUnlock()
		if r.peer != nil {
			i.state = serverrt.StateStopped
		}
		r.insts[id] = i
	}
	return i
}

// emit must be called with i.mu held.
func (i *mirror) emit(ev serverrt.Event) {
	switch ev.Type {
	case "line":
		i.history = append(i.history, ev.Line)
		if len(i.history) > historyLines {
			i.history = i.history[len(i.history)-historyLines:]
		}
		if i.onLine != nil {
			i.onLine(ev.Line)
		}
	case "state":
		i.state = ev.State
		if i.onState != nil {
			i.onState(ev.State)
		}
	case "install":
		i.install = ev.Install
	case "progress":
		i.task = ev.Progress
	}
	for c := range i.subs {
		select {
		case c <- ev:
		default: // slow subscriber
		}
	}
}

// ---- connection lifecycle (called by the hub) ----

func (r *Remote) attach(ctx context.Context, p *protocol.Peer, docker bool, features []string, restore nodeapi.Restore) error {
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var got map[string]nodeapi.Restored
	if err := p.Call(cctx, nodeapi.CallRestore, restore, &got); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	r.mu.Lock()
	r.peer, r.docker, r.features = p, docker, features
	r.mu.Unlock()
	for _, s := range restore.Servers {
		i := r.inst(s.ID)
		g, ok := got[s.ID]
		i.mu.Lock()
		if ok {
			i.history = g.Snapshot.History
			i.install = g.Snapshot.Install
			i.task = g.Snapshot.Progress
			i.canCommand, i.proxyProtocol = g.CanCommand, g.ProxyProtocol
			i.startedAt = time.Time{}
			if g.StartedAt > 0 {
				i.startedAt = time.Unix(g.StartedAt, 0)
			}
			i.emit(serverrt.Event{Type: "state", State: g.Snapshot.State})
		} else {
			i.emit(serverrt.Event{Type: "state", State: serverrt.StateStopped})
		}
		i.mu.Unlock()
	}
	return nil
}

func (r *Remote) detach(p *protocol.Peer) {
	r.mu.Lock()
	if r.peer != p {
		r.mu.Unlock()
		return
	}
	r.peer = nil
	insts := make([]*mirror, 0, len(r.insts))
	for _, i := range r.insts {
		insts = append(insts, i)
	}
	r.mu.Unlock()
	for _, i := range insts {
		i.mu.Lock()
		i.canCommand = false
		if i.task != nil {
			i.emit(serverrt.Event{Type: "progress"}) // ends with the connection
		}
		i.emit(serverrt.Event{Type: "line", Line: "\x1b[38;2;155;209;75m[craterium]\x1b[0m The node's agent disconnected. The server may still be running; its state shows again when the agent is back."})
		i.emit(serverrt.Event{Type: "state", State: serverrt.StateUnknown})
		i.mu.Unlock()
	}
}

// notified handles a notification from the agent.
func (r *Remote) notified(env protocol.Envelope) {
	switch env.Type {
	case nodeapi.NotifyEvent:
		var e nodeapi.Event
		if env.Decode(&e) != nil || e.ID == "" {
			return
		}
		i := r.inst(e.ID)
		i.mu.Lock()
		if e.Event.Type == "state" {
			i.canCommand, i.proxyProtocol = e.CanCommand, e.ProxyProtocol
			if e.StartedAt > 0 {
				i.startedAt = time.Unix(e.StartedAt, 0)
			}
		}
		i.emit(e.Event)
		i.mu.Unlock()
	case nodeapi.NotifyInstallResult:
		var e nodeapi.InstallResult
		if env.Decode(&e) != nil || e.ID == "" {
			return
		}
		// only for servers that live on this node
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if v, err := r.hub.store.Server(ctx, e.ID); err != nil || v.NodeID != r.nodeID {
			return
		}
		var err error
		if e.OnlyState {
			err = r.hub.store.SetInstallState(ctx, e.ID, e.State)
		} else {
			err = r.hub.store.SetInstallResult(ctx, e.ID, e.State, e.Error, e.MCVersion, e.Build, e.JavaMajor, e.Launch)
		}
		if err != nil {
			r.log.Warn("store install result", "server", e.ID, "err", err)
		}
	case nodeapi.NotifyMetrics:
		var m nodeapi.Metrics
		if env.Decode(&m) == nil {
			r.hub.storeMetrics(r.nodeID, m)
		}
	case nodeapi.NotifyProgress:
		var p nodeapi.Progress
		if env.Decode(&p) != nil {
			return
		}
		r.mu.Lock()
		fn := r.watchers[progressKey(p.Server, p.Task, p.ID)]
		r.mu.Unlock()
		if fn != nil {
			fn(p.Progress)
		}
	}
}

func progressKey(server, task, id string) string { return server + "\x00" + task + "\x00" + id }

// watchProgress passes the agent's progress notifications for one call to
// fn until the returned func is called. Agents before them send none.
func (r *Remote) watchProgress(server, task, id string, fn progress.Func) func() {
	if fn == nil {
		return func() {}
	}
	k := progressKey(server, task, id)
	r.mu.Lock()
	if r.watchers == nil {
		r.watchers = map[string]progress.Func{}
	}
	r.watchers[k] = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.watchers, k)
		r.mu.Unlock()
	}
}

// HasFeature reports whether the connected agent announced f (nodeapi.Feature*).
func (r *Remote) HasFeature(f string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peer != nil && slices.Contains(r.features, f)
}

// ---- nodes.Runtime ----

func (r *Remote) peerOrErr() (*protocol.Peer, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peer == nil {
		return nil, errOffline
	}
	return r.peer, nil
}

var errOffline = nodes.ErrOffline

func (r *Remote) call(typ string, params any) error {
	p, err := r.peerOrErr()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	err = p.Call(ctx, typ, params, nil)
	var re *protocol.RemoteError
	switch {
	case errors.Is(err, protocol.ErrClosed):
		return errOffline
	case errors.As(err, &re):
		switch re.Code {
		case nodeapi.CodeRunning:
			return serverrt.ErrRunning
		case nodeapi.CodeNotRunning:
			return serverrt.ErrNotRunning
		case nodeapi.CodeBusy:
			return serverrt.ErrBusy
		case nodeapi.CodeMemory:
			return fmt.Errorf("%w%s", serverrt.ErrMemory, strings.TrimPrefix(re.Message, serverrt.ErrMemory.Error()))
		}
	}
	return err
}

func (r *Remote) Status(id string) (serverrt.State, time.Time) {
	i := r.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.state, i.startedAt
}

func (r *Remote) Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	i := r.inst(id)
	c := make(chan serverrt.Event, 512)
	i.mu.Lock()
	snap := serverrt.Snapshot{History: append([]string(nil), i.history...), State: i.state, Install: append([]serverrt.InstallStep(nil), i.install...), Progress: i.task}
	i.subs[c] = struct{}{}
	i.mu.Unlock()
	return snap, c, func() {
		i.mu.Lock()
		delete(i.subs, c)
		i.mu.Unlock()
	}
}

func (r *Remote) CanCommand(id string) bool {
	i := r.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.canCommand
}

func (r *Remote) ProxyProtocol(id string) bool {
	i := r.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.proxyProtocol
}

func (r *Remote) HasDocker() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peer != nil && r.docker
}

func (r *Remote) Install(s *serverrt.Server, acceptEULA bool) {
	if err := r.heldErr(s.ID); err != nil {
		r.Note(s.ID, "\x1b[31mInstall refused:\x1b[0m %v", err)
		return
	}
	url := ""
	if r.hub.apiURL != nil {
		url = r.hub.apiURL(context.Background())
	}
	// the install runs on the node; progress and the result come as notifications
	if err := r.call(nodeapi.CallInstall, nodeapi.Install{Server: s, AcceptEULA: acceptEULA, APIURL: url}); err != nil {
		r.Note(s.ID, "\x1b[31mInstall failed to start:\x1b[0m %v", err)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = r.hub.store.SetInstallResult(ctx, s.ID, serverrt.InstallFailed, "The node could not start the install: "+err.Error(),
			s.MCVersion, s.Build, s.JavaMajor, s.Launch)
	}
}

func (r *Remote) Start(s *serverrt.Server) error {
	if err := r.heldErr(s.ID); err != nil {
		return err
	}
	return r.call(nodeapi.CallStart, nodeapi.ServerParams{Server: s})
}

func (r *Remote) Restart(s *serverrt.Server) error {
	if err := r.heldErr(s.ID); err != nil {
		return err
	}
	return r.call(nodeapi.CallRestart, nodeapi.ServerParams{Server: s})
}

func (r *Remote) Stop(id string) error { return r.call(nodeapi.CallStop, nodeapi.IDParams{ID: id}) }
func (r *Remote) Kill(id string) error { return r.call(nodeapi.CallKill, nodeapi.IDParams{ID: id}) }

func (r *Remote) Delete(ctx context.Context, id string) error {
	if err := r.heldErr(id); err != nil {
		return serverrt.ErrBusy
	}
	err := r.call(nodeapi.CallDelete, nodeapi.IDParams{ID: id})
	if err == nil {
		r.mu.Lock()
		delete(r.insts, id)
		r.mu.Unlock()
	}
	return err
}

func (r *Remote) Command(id, line string) error {
	return r.call(nodeapi.CallCommand, nodeapi.Command{ID: id, Line: line})
}

func (r *Remote) CommandEcho(id, line, echo string) error {
	return r.call(nodeapi.CallCommand, nodeapi.Command{ID: id, Line: line, Echo: echo})
}

var errProbeTooOld = errors.New("the agent on this node is too old to report TPS; update it in Settings, Updates")

// Probe runs serverrt.Manager.Probe on the agent.
func (r *Remote) Probe(ctx context.Context, id, kind string) (serverrt.TickStats, error) {
	var st serverrt.TickStats
	p, err := r.peerOrErr()
	if err != nil {
		return st, err
	}
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	err = p.Call(cctx, nodeapi.CallProbe, nodeapi.Probe{ID: id, Kind: kind}, &st)
	var re *protocol.RemoteError
	switch {
	case err == nil:
		return st, nil
	case errors.Is(err, protocol.ErrClosed):
		return st, errOffline
	case errors.As(err, &re):
		switch re.Code {
		case "unknown_call":
			return st, errProbeTooOld
		case nodeapi.CodeNotRunning:
			return st, serverrt.ErrNotRunning
		case nodeapi.CodeProbeUnsupported:
			return st, serverrt.ErrProbeUnsupported
		case nodeapi.CodeProbeBusy:
			return st, serverrt.ErrProbeBusy
		case nodeapi.CodeNoAnswer:
			return st, serverrt.ErrNoAnswer
		}
		return st, errors.New(re.Message)
	}
	return st, err
}

func (r *Remote) Note(id, format string, a ...any) {
	text := fmt.Sprintf(format, a...)
	if err := r.call(nodeapi.CallNote, nodeapi.Note{ID: id, Text: text}); err != nil {
		// keep it visible in the panel at least
		i := r.inst(id)
		i.mu.Lock()
		i.emit(serverrt.Event{Type: "line", Line: "\x1b[38;2;155;209;75m[craterium]\x1b[0m " + text})
		i.mu.Unlock()
	}
}

// DialGame asks the agent to open a stream to the server's game port.
func (r *Remote) DialGame(ctx context.Context, s *serverrt.Server) (net.Conn, error) {
	p, err := r.peerOrErr()
	if err != nil {
		return nil, err
	}
	token, _ := auth.NewToken("crst_")
	ch := r.hub.expectStream(token, r.nodeID)
	defer r.hub.forgetStream(token)
	cctx, cancel := context.WithTimeout(ctx, streamTimeout)
	defer cancel()
	if err := p.Call(cctx, nodeapi.CallStream, nodeapi.StreamOpen{Token: token, Kind: nodeapi.StreamGame, Server: s.ID}, nil); err != nil {
		return nil, err
	}
	select {
	case c := <-ch:
		return c, nil
	case <-cctx.Done():
		return nil, errors.New("the node did not open the game stream in time")
	}
}

// Update asks the node's agent to check for or install its newest release.
func (r *Remote) Update(ctx context.Context, in nodeapi.AgentUpdate) (nodeapi.AgentUpdateResult, error) {
	var out nodeapi.AgentUpdateResult
	p, err := r.peerOrErr()
	if err != nil {
		return out, err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Minute) // download and verify
	defer cancel()
	err = p.Call(cctx, nodeapi.CallUpdate, in, &out)
	return out, err
}

// Register tells the agent about a server it does not run yet (a copy or a
// server moved onto this node), so it accepts files and backup calls for it.
// It is servers.restore with that one server: after the first restore of a
// connection the agent only adds servers it does not track, so every agent
// version understands it and running servers are never touched.
func (r *Remote) Register(ctx context.Context, s *serverrt.Server) error {
	p, err := r.peerOrErr()
	if err != nil {
		return err
	}
	r.hub.mu.RLock()
	behind := r.hub.behindProxy
	r.hub.mu.RUnlock()
	cctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var got map[string]nodeapi.Restored
	if err := p.Call(cctx, nodeapi.CallRestore, nodeapi.Restore{Servers: []*serverrt.Server{s}, BehindProxy: behind}, &got); err != nil {
		return backupErr(err)
	}
	i := r.inst(s.ID)
	i.mu.Lock()
	st := serverrt.StateStopped
	if g, ok := got[s.ID]; ok && g.Snapshot.State != "" {
		st = g.Snapshot.State
	}
	i.emit(serverrt.Event{Type: "state", State: st})
	i.mu.Unlock()
	return nil
}
