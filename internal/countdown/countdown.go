// Package countdown warns players in game before a restart or a stop and
// then does it. Restart and Stop from the panel (with a warning chosen by the
// user) and scheduled restarts use it alike.
//
// A countdown runs in the panel, detached from the request that started it,
// and holds the server's task lock (internal/backup) from the first warning
// until the server is stopped and, for a restart, started again: backups,
// restores, copies and moves of the server wait or are refused meanwhile, and
// there is never more than one countdown per server. It ends early when
// nobody is online (asked at every warning, and every 30 seconds between
// them when asking is cheap), when someone presses Restart or Stop with "now"
// (Now), and stops without doing anything when it is canceled (Cancel) or the
// server stops or crashes on its own.
package countdown

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/chat"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Actions.
const (
	Restart = "restart"
	Stop    = "stop"
)

// Sources: who started a countdown.
const (
	SourcePanel    = "panel"
	SourceSchedule = "schedule"
)

// MaxSeconds bounds a countdown (30 minutes).
const MaxSeconds = 30 * 60

// Message texts: an admin may change them in Settings. {time} becomes "5
// minutes", "30 seconds" and so on.
const (
	DefaultRestartText = "Server restarts in {time}."
	DefaultStopText    = "Server stops in {time}."
	// MaxText bounds a text as typed (the expanded text stays below
	// chat.MaxText).
	MaxText = 120
)

// Settings keys of the texts.
const (
	SettingRestartText = "warn_restart_text"
	SettingStopText    = "warn_stop_text"
)

var (
	// ErrActive: a countdown already runs for the server.
	ErrActive = errors.New("a countdown is already running for this server")
	// ErrNobodyOnline: Start found nobody online; nothing was started, the
	// caller acts at once.
	ErrNobodyOnline = errors.New("nobody is online")
	// ErrCanceled: Cancel ended the countdown; nothing was done.
	ErrCanceled = errors.New("the countdown was canceled")
	// ErrStopped: the server stopped or crashed during the countdown.
	ErrStopped = errors.New("the server stopped during the countdown")
	// ErrProxy: a proxy has no chat of its own to warn in.
	ErrProxy = errors.New("a proxy cannot warn players: it has no chat of its own; warn on the servers behind it, or restart it now")
	// ErrNoCommands: the panel cannot send console commands to the server.
	ErrNoCommands = errors.New("the panel cannot send commands to this server right now, so it cannot warn players")
	// ErrNotRunning: only a running server can be warned.
	ErrNotRunning = errors.New("the server is not running")
)

// Runtime is what a countdown needs of the server's node (nodes.Runtime).
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	CanCommand(id string) bool
	CommandEcho(id, line, echo string) error
	Note(id, format string, a ...any)
	Stop(id string) error
	WaitStopped(id string, d time.Duration) bool
	Start(s *serverrt.Server) error
}

// Status of a running countdown, for the server's header.
type Status struct {
	Action string `json:"action"` // restart or stop
	Source string `json:"source"` // panel or schedule
	// By: the user who started it, or the schedule's name.
	By string `json:"by,omitempty"`
	// Seconds is the whole countdown, Left what is left of it when this was
	// read, At when the action is due (the browser counts down from Left, so
	// a clock that is off does not matter).
	Seconds int       `json:"seconds"`
	Left    int       `json:"left"`
	At      time.Time `json:"at"`
}

// Request starts a countdown.
type Request struct {
	Server  *store.Server
	Runtime Runtime
	Action  string
	Seconds int
	Source  string
	By      string
	// Done is called when a detached countdown (Start) ended.
	Done func(Result)
}

// Result is how a countdown ended.
type Result struct {
	// Action is what was done ("" when nothing was: canceled, stopped).
	Action string
	// Early says why it ended before its time: "nobody is online" or
	// "now"; "" when it ran to the end.
	Early string
	// By is who canceled it or pressed "now".
	By  string
	Err error
}

type run struct {
	status  Status
	left    int
	end     time.Time
	cancel  context.CancelFunc
	by      string      // who canceled or pressed now
	fire    chan string // an action to do now
	warned  bool
	started time.Time
}

// Service runs countdowns. Set the fields before the first Start or Run.
type Service struct {
	st  *store.Store
	bk  *backup.Service
	log *slog.Logger

	// Online counts the players on a running server: n, whether asking is
	// cheap (the built-in proxy's list, not a console "list") and whether
	// the count is known at all. nil: never known.
	Online func(ctx context.Context, v *store.Server) (n int, cheap, known bool)
	// CanStart refuses a restart before the server is stopped (the disk
	// quota); nil allows all.
	CanStart func(ctx context.Context, v *store.Server) error

	tick        time.Duration // a second; shorter in tests
	poll        int           // ticks between cheap player checks
	stopTimeout time.Duration

	mu      sync.Mutex
	runs    map[string]*run
	stopped map[string]time.Time // stop countdowns that ended in a crash
	wg      sync.WaitGroup
}

// New makes a service.
func New(st *store.Store, bk *backup.Service, log *slog.Logger) *Service {
	return &Service{st: st, bk: bk, log: log, tick: time.Second, poll: 30, stopTimeout: 75 * time.Second,
		runs: map[string]*run{}, stopped: map[string]time.Time{}}
}

// SetTick shortens the countdown unit (tests in other packages).
func (s *Service) SetTick(d time.Duration, stopTimeout time.Duration) {
	s.tick, s.stopTimeout = d, stopTimeout
}

// Wait blocks until every detached countdown ended (tests, shutdown).
func (s *Service) Wait() { s.wg.Wait() }

// Status is the running countdown of a server, or nil.
func (s *Service) Status(id string) *Status {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return nil
	}
	st := r.status
	st.Left = r.left
	st.At = time.Now().Add(time.Duration(r.left) * s.tick).UTC().Truncate(time.Second)
	return &st
}

// Cancel ends a server's countdown without doing anything; it reports
// whether one ran. by names who canceled it.
func (s *Service) Cancel(id, by string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return false
	}
	r.by = by
	r.cancel()
	return true
}

// Now ends a server's countdown at once and does action (restart or stop)
// instead of waiting; it reports whether a countdown ran.
func (s *Service) Now(id, action, by string) bool {
	if s == nil || (action != Restart && action != Stop) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.runs[id]
	if r == nil {
		return false
	}
	r.by = by
	select {
	case r.fire <- action:
	default: // already asked
	}
	return true
}

// StopPending reports whether the server was being stopped with a warning:
// a stop countdown runs, or one ended in a crash within the last two
// minutes. The automatic restart after a crash leaves such a server down.
// The second case is answered once.
func (s *Service) StopPending(id string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.runs[id]; r != nil && r.status.Action == Stop {
		return true
	}
	if at, ok := s.stopped[id]; ok {
		delete(s.stopped, id)
		return time.Since(at) < 2*time.Minute
	}
	return false
}

// check refuses what cannot be counted down.
func check(req Request) error {
	if req.Action != Restart && req.Action != Stop {
		return fmt.Errorf("unknown action %q", req.Action)
	}
	if req.Seconds < 1 || req.Seconds > MaxSeconds {
		return fmt.Errorf("the warning must be 1 to %d seconds", MaxSeconds)
	}
	if req.Server.Kind == "proxy" {
		return ErrProxy
	}
	if st, _ := req.Runtime.Status(req.Server.ID); st != serverrt.StateRunning {
		return ErrNotRunning
	}
	if !req.Runtime.CanCommand(req.Server.ID) {
		return ErrNoCommands
	}
	return nil
}

// Start begins a countdown in the background and returns its status. It
// fails with ErrActive while another one runs, with backup.ErrBusy while a
// backup, restore or copy holds the server, and with ErrNobodyOnline (and
// starts nothing) when nobody is online: the caller then acts at once.
func (s *Service) Start(req Request) (*Status, error) {
	if err := check(req); err != nil {
		return nil, err
	}
	id := req.Server.ID
	s.mu.Lock()
	busy := s.runs[id] != nil
	s.mu.Unlock()
	if busy {
		return nil, ErrActive
	}
	if s.empty(context.Background(), req.Server) {
		return nil, ErrNobodyOnline
	}
	unlock := func() {}
	if s.bk != nil {
		u, err := s.bk.TryLock(id, backup.Operation{Kind: req.Action, Step: "countdown"})
		if err != nil {
			return nil, err
		}
		unlock = u
	}
	ctx, cancel := context.WithCancel(context.Background())
	r, err := s.register(req, cancel)
	if err != nil {
		cancel()
		unlock()
		return nil, err
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		res := s.run(ctx, req, r)
		unlock()
		if req.Done != nil {
			req.Done(res)
		}
	}()
	return s.Status(id), nil
}

// Run counts down and acts in the caller's goroutine; the caller holds the
// server's task lock (the scheduler). A proxy, or a server that cannot take
// commands, is not warned: it is restarted or stopped at once. Seconds may
// be 0 (no warning).
func (s *Service) Run(ctx context.Context, req Request) Result {
	if req.Action != Restart && req.Action != Stop {
		return Result{Err: fmt.Errorf("unknown action %q", req.Action)}
	}
	req.Seconds = min(max(req.Seconds, 0), MaxSeconds)
	if req.Server.Kind == "proxy" || !req.Runtime.CanCommand(req.Server.ID) {
		req.Seconds = 0
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r, err := s.register(req, cancel)
	if err != nil {
		return Result{Err: err}
	}
	return s.run(ctx, req, r)
}

func (s *Service) register(req Request, cancel context.CancelFunc) (*run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.runs[req.Server.ID] != nil {
		return nil, ErrActive
	}
	r := &run{
		status: Status{Action: req.Action, Source: req.Source, By: req.By, Seconds: req.Seconds},
		left:   req.Seconds, cancel: cancel, fire: make(chan string, 1), started: time.Now(),
	}
	s.runs[req.Server.ID] = r
	delete(s.stopped, req.Server.ID)
	return r, nil
}

func (s *Service) run(ctx context.Context, req Request, r *run) Result {
	v, rt := req.Server, req.Runtime
	defer func() {
		s.mu.Lock()
		delete(s.runs, v.ID)
		s.mu.Unlock()
	}()
	action, early, err := s.count(ctx, req, r)
	s.mu.Lock()
	by := r.by
	s.mu.Unlock()
	if err != nil {
		switch {
		case errors.Is(err, ErrCanceled):
			rt.Note(v.ID, "%s canceled by %s.", noun(req.Action), cmpOr(by, "a user"))
			if r.warned {
				s.say(rt, v, noun(req.Action)+" canceled.", "yellow")
			}
		case errors.Is(err, ErrStopped):
			st, _ := rt.Status(v.ID)
			if req.Action == Stop && st == serverrt.StateCrashed {
				s.mu.Lock()
				s.stopped[v.ID] = time.Now()
				s.mu.Unlock()
			}
			rt.Note(v.ID, "The %s countdown ended: the server stopped.", req.Action)
		}
		return Result{Err: err, By: by}
	}
	switch early {
	case "nobody is online":
		rt.Note(v.ID, "Nobody is online: %s now.", gerund(action))
	case "now":
		rt.Note(v.ID, "%s now (%s).", capitalize(gerund(action)), cmpOr(by, "a user"))
	}
	if early != "now" {
		by = ""
	}
	return Result{Action: action, Early: early, By: by, Err: s.act(ctx, rt, v, action)}
}

// act stops the server and, for a restart, starts it again.
func (s *Service) act(ctx context.Context, rt Runtime, v *store.Server, action string) error {
	// the countdown's own context may be canceled now; the action goes on
	ctx = context.WithoutCancel(ctx)
	if action == Restart && s.CanStart != nil {
		// refuse before stopping it: it could not start again
		if err := s.CanStart(ctx, v); err != nil {
			return err
		}
	}
	s.step(v.ID, "stopping")
	if err := rt.Stop(v.ID); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
		return err
	}
	if !rt.WaitStopped(v.ID, s.stopTimeout) {
		return fmt.Errorf("the server did not stop within %s", s.stopTimeout)
	}
	if action == Stop {
		return nil
	}
	s.step(v.ID, "starting")
	fresh, err := s.st.Server(ctx, v.ID) // settings may have changed meanwhile
	if err != nil {
		return err
	}
	spec := fresh.Spec()
	spec.IgnoreMemory = true // it ran until now
	return rt.Start(spec)
}

func (s *Service) step(id, step string) {
	if s.bk != nil {
		s.bk.SetStep(id, step)
	}
}

// empty reports whether nobody is online for sure.
func (s *Service) empty(ctx context.Context, v *store.Server) bool {
	n, _, known := s.online(ctx, v)
	return known && n == 0
}

func (s *Service) online(ctx context.Context, v *store.Server) (n int, cheap, known bool) {
	if s.Online == nil {
		return 0, false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return s.Online(ctx, v)
}

// count waits for the countdown, warning at its marks. It returns the action
// to do and why it is early, or ErrCanceled / ErrStopped.
func (s *Service) count(ctx context.Context, req Request, r *run) (action, early string, err error) {
	v, rt := req.Server, req.Runtime
	action = req.Action
	if req.Seconds <= 0 {
		return action, "", nil
	}
	texts := s.texts(ctx)
	rich := Rich(v)
	chatMarks, barMarks := Marks(req.Seconds, rich)
	cheap := false
	start := time.Now()
	for left := req.Seconds; left > 0; left-- {
		s.mu.Lock()
		r.left = left
		s.mu.Unlock()
		if st, _ := rt.Status(v.ID); st != serverrt.StateRunning && st != serverrt.StateUnknown {
			return "", "", ErrStopped
		}
		elapsed := req.Seconds - left
		if chatMarks[left] || cheap && elapsed > 0 && elapsed%s.poll == 0 {
			n, c, known := s.online(ctx, v)
			cheap = c
			if known && n == 0 {
				return action, "nobody is online", nil
			}
		}
		text := Message(texts, action, left)
		if chatMarks[left] {
			color := "gold"
			if left <= 10 {
				color = "red"
			}
			if rich {
				s.send(rt, v, text, color, false)
			} else {
				s.say(rt, v, text, "")
			}
			r.warned = true
		}
		if barMarks[left] {
			s.send(rt, v, text, "red", true)
			r.warned = true
		}
		// the time is kept against the start, so slow commands do not stretch it
		t := time.NewTimer(time.Until(start.Add(time.Duration(elapsed+1) * s.tick)))
		select {
		case <-ctx.Done():
			t.Stop()
			return "", "", ErrCanceled
		case a := <-r.fire:
			t.Stop()
			return a, "now", nil
		case <-t.C:
		}
	}
	s.mu.Lock()
	r.left = 0
	s.mu.Unlock()
	select {
	case a := <-r.fire:
		return a, "now", nil
	default:
	}
	return action, "", nil
}

// send shows text to every player with tellraw or in the action bar.
func (s *Service) send(rt Runtime, v *store.Server, text, color string, actionbar bool) {
	cmd, err := chat.Broadcast(text, color, actionbar)
	if err != nil {
		s.say(rt, v, text, "")
		return
	}
	if err := rt.CommandEcho(v.ID, cmd, echo(text)); err != nil && s.log != nil {
		s.log.Debug("countdown warning", "server", v.ID, "err", err)
	}
}

// say is the plain fallback (and the cancel message on old servers); color
// "" always uses say, otherwise tellraw where the server has it.
func (s *Service) say(rt Runtime, v *store.Server, text, color string) {
	if color != "" && Rich(v) {
		s.send(rt, v, text, color, false)
		return
	}
	cmd, err := chat.Say(text)
	if err != nil {
		return
	}
	if err := rt.CommandEcho(v.ID, cmd, echo(text)); err != nil && s.log != nil {
		s.log.Debug("countdown warning", "server", v.ID, "err", err)
	}
}

// echo is the console line of a warning: the text, not the JSON that carries it.
func echo(text string) string {
	return "\x1b[38;2;85;170;255m[Panel]\x1b[0m \x1b[38;2;148;157;148m" + text + "\x1b[0m"
}

// Texts are the message templates.
type Texts struct{ Restart, Stop string }

func (s *Service) texts(ctx context.Context) Texts {
	t := Texts{Restart: DefaultRestartText, Stop: DefaultStopText}
	if s.st == nil {
		return t
	}
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return t
	}
	if c, err := CleanTemplate(kv[SettingRestartText]); err == nil && c != "" {
		t.Restart = c
	}
	if c, err := CleanTemplate(kv[SettingStopText]); err == nil && c != "" {
		t.Stop = c
	}
	return t
}

// CleanTemplate checks a message text an admin typed: one line of plain
// text, at most MaxText characters, no "§" color codes, no control
// characters (chat.CleanText). "" means the default.
func CleanTemplate(t string) (string, error) {
	t = strings.TrimSpace(t)
	if t == "" {
		return "", nil
	}
	if utf8.RuneCountInString(t) > MaxText {
		return "", fmt.Errorf("a message has at most %d characters", MaxText)
	}
	c, err := chat.CleanText(t)
	if err != nil {
		return "", errors.New("a message must be one line of plain text, without § color codes or control characters")
	}
	return c, nil
}

// Message is the warning left seconds before action.
func Message(t Texts, action string, left int) string {
	tpl := t.Restart
	if action == Stop {
		tpl = t.Stop
	}
	return strings.ReplaceAll(tpl, "{time}", Duration(left))
}

// Duration says a number of seconds in words: "5 minutes", "1 minute",
// "90 seconds", "1 second".
func Duration(sec int) string {
	switch {
	case sec >= 60 && sec%60 == 0:
		if sec == 60 {
			return "1 minute"
		}
		return strconv.Itoa(sec/60) + " minutes"
	case sec == 1:
		return "1 second"
	}
	return strconv.Itoa(sec) + " seconds"
}

// marks in seconds before the action. Plain "say" counts the last seconds
// in chat; tellraw servers count them in the action bar instead.
var (
	longMarks  = []int{1800, 900, 600, 300, 120, 60, 30, 10}
	shortMarks = []int{5, 4, 3, 2, 1}
)

// Marks returns when to warn in chat and in the action bar.
func Marks(seconds int, rich bool) (chatMarks, barMarks map[int]bool) {
	chatMarks, barMarks = map[int]bool{seconds: true}, map[int]bool{}
	for _, m := range longMarks {
		if m < seconds {
			chatMarks[m] = true
		}
	}
	for _, m := range shortMarks {
		if m < seconds && !rich {
			chatMarks[m] = true
		}
	}
	if rich {
		for m := min(seconds, 10); m >= 1; m-- {
			barMarks[m] = true
		}
	}
	return chatMarks, barMarks
}

var (
	releaseRe  = regexp.MustCompile(`^(\d+)\.(\d+)`)
	snapshotRe = regexp.MustCompile(`^(\d\d)w\d\d[a-z]$`)
)

// Rich reports whether the server takes tellraw and the action bar with a
// JSON text component: Java servers from 1.13 on (snapshots from 2018 on,
// the 26.x scheme). Unknown versions, proxies and older servers get "say".
func Rich(v *store.Server) bool {
	if v.Kind == "proxy" {
		return false
	}
	ver := strings.TrimSpace(v.MCVersion)
	if m := releaseRe.FindStringSubmatch(ver); m != nil {
		major, _ := strconv.Atoi(m[1])
		minor, _ := strconv.Atoi(m[2])
		return major > 1 || major == 1 && minor >= 13
	}
	if m := snapshotRe.FindStringSubmatch(ver); m != nil {
		y, _ := strconv.Atoi(m[1])
		return y >= 18
	}
	return false
}

func noun(action string) string {
	if action == Stop {
		return "Stop"
	}
	return "Restart"
}

func gerund(action string) string {
	if action == Stop {
		return "stopping"
	}
	return "restarting"
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
