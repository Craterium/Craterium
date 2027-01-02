package serverrt

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
)

// "Done (3.214s)! For help, type "help"" (vanilla, Paper, Fabric, Forge, Velocity)
var doneRe = regexp.MustCompile(`Done \(\d+[.,]?\d*s\)!`)

// pidfile ties a running process to a server across panel restarts.
type pidfile struct {
	PID       int       `json:"pid,omitempty"`
	Container string    `json:"container,omitempty"` // Docker runtime
	Token     string    `json:"token"`
	StartedAt time.Time `json:"started_at"`
	Kind      string    `json:"kind"`
	// ProxyProtocol: the server was started expecting a PROXY v2 header
	ProxyProtocol bool `json:"proxy_protocol,omitempty"`
}

func (m *Manager) pidPath(id string) string { return filepath.Join(m.meta(id), "pid.json") }
func (m *Manager) logPath(id string) string { return filepath.Join(m.meta(id), "console.log") }

// Start launches an installed server.
func (m *Manager) Start(s *Server) (err error) {
	if s.InstallState != InstallInstalled {
		return errors.New("the server is not installed yet")
	}
	i := m.inst(s.ID)
	i.mu.Lock()
	if err := i.heldErr(); err != nil {
		i.mu.Unlock()
		return err
	}
	switch i.state {
	case StateRunning, StateStarting:
		i.mu.Unlock()
		return ErrRunning
	case StateInstalling, StateStopping:
		i.mu.Unlock()
		return ErrBusy
	}
	i.mu.Unlock()

	if s.Runtime == "docker" && m.DockerPending() {
		return errDockerWait
	}
	release, err := m.claimMemory(s)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			release()
		}
	}()

	docker := s.Runtime == "docker"
	args, err := javaArgs(s, docker)
	if err != nil {
		return err
	}
	java := "java"
	if !docker {
		if java, err = m.pickJava(s.JavaMajor); err != nil {
			return err
		}
	}

	// the server's database (pkg/serverdb) runs before the server does
	if err := m.runBeforeStart(s); err != nil {
		return err
	}

	// port, bind address and PROXY protocol are managed: the file editor or an
	// upload may have changed them
	proxyProtocol, err := m.prepareNetwork(s)
	if err != nil {
		return err
	}

	meta := m.meta(s.ID)
	if err := os.MkdirAll(meta, 0o700); err != nil {
		return err
	}
	// an older panel kept its state in the server folder; nothing uses it now
	_ = os.RemoveAll(filepath.Join(m.Dir(s.ID), legacyMeta))
	logf, err := os.OpenFile(m.logPath(s.ID), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	if docker {
		return m.startDocker(s, i, args, proxyProtocol, logf)
	}
	childIn, panelIn, closeChild, err := openStdin(meta)
	if err != nil {
		logf.Close()
		return fmt.Errorf("console input: %w", err)
	}

	cmd := exec.Command(java, args...)
	cmd.Dir = m.Dir(s.ID)
	cmd.Env = append(serverEnv(), "CRATERIUM_SERVER_ID="+s.ID)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = childIn, logf, logf
	setProcAttr(cmd)
	err = cmd.Start()
	logf.Close()
	if closeChild {
		childIn.Close()
	}
	if err != nil {
		panelIn.Close()
		return fmt.Errorf("start java: %w", err)
	}

	pid := cmd.Process.Pid
	token, _ := procToken(pid)
	pf, _ := json.Marshal(pidfile{PID: pid, Token: token, StartedAt: time.Now(), Kind: s.Kind, ProxyProtocol: proxyProtocol})
	_ = os.WriteFile(m.pidPath(s.ID), pf, 0o640)

	i.mu.Lock()
	i.install = nil // the install screen is only for servers that never ran
	i.stdin = panelIn
	i.stopCmd = stopCommand(s.Kind)
	proc := cmd.Process
	i.kill = proc.Kill
	i.pid = pid
	i.heapMB = max(s.MemoryMB, 256)
	i.done = make(chan struct{})
	i.stopping = false
	i.adopted = false
	i.proxyProtocol = proxyProtocol
	i.startedAt = time.Now()
	done := i.done
	i.mu.Unlock()
	i.note("Starting with %d MB RAM: java %s", max(s.MemoryMB, 256), strings.Join(args, " "))
	i.setState(StateStarting)
	m.log.Info("server started", "server", s.Name, "pid", pid)

	tailed := make(chan struct{})
	go m.tail(s.ID, i, 0, done, tailed)
	go func() {
		err := cmd.Wait()
		m.exited(s, i, cmd.ProcessState.ExitCode(), err, tailed)
	}()
	return nil
}

// javaArgs are the arguments after "java". inContainer: the server runs on Linux
// whatever the panel's OS is.
func javaArgs(s *Server, inContainer bool) ([]string, error) {
	var launch Launch
	_ = json.Unmarshal([]byte(s.Launch), &launch)
	mem := max(s.MemoryMB, 256)
	xms := min(mem, 1024)
	if slices.Contains(s.JVMArgs, "-XX:+AlwaysPreTouch") {
		xms = mem // pre-touching a small initial heap would be pointless
	}
	args := []string{fmt.Sprintf("-Xms%dM", xms), fmt.Sprintf("-Xmx%dM", mem)}
	args = append(args, s.JVMArgs...)
	if s.Kind != "proxy" {
		// colored, line-based console without a TTY
		args = append(args, "-Dterminal.jline=false", "-Dterminal.ansi=true")
	}
	switch {
	case launch.Jar != "":
		args = append(args, "-jar", launch.Jar)
	case runtime.GOOS == "windows" && !inContainer && launch.ArgsWindows != "":
		args = append(args, "@"+launch.ArgsWindows)
	case launch.ArgsUnix != "":
		args = append(args, "@"+launch.ArgsUnix)
	default:
		return nil, errors.New("no launch information; reinstall the server")
	}
	switch {
	case s.Kind != "proxy":
		args = append(args, "nogui")
	case s.Software == "velocity":
		// Velocity reads its port from velocity.toml; the flag overrides it
		args = append(args, "--port", fmt.Sprint(s.Port))
	}
	return args, nil
}

func stopCommand(kind string) string {
	switch kind {
	case "proxy":
		return "end"
	case KindGeyser:
		return "geyser stop"
	}
	return "stop"
}

// adopt reconnects to a server process started by an earlier panel process.
func (m *Manager) adopt(s *Server, i *instance) {
	b, err := os.ReadFile(m.pidPath(s.ID))
	if err != nil {
		return
	}
	var pf pidfile
	if json.Unmarshal(b, &pf) != nil || (pf.Container != "") != (s.Runtime == "docker") {
		_ = os.Remove(m.pidPath(s.ID))
		return
	}
	if pf.Container != "" {
		m.adoptDocker(s, i, pf)
		return
	}
	if pf.PID <= 0 {
		_ = os.Remove(m.pidPath(s.ID))
		return
	}
	token, alive := procToken(pf.PID)
	if !alive || (pf.Token != "" && token != pf.Token) {
		_ = os.Remove(m.pidPath(s.ID))
		return
	}
	proc, err := os.FindProcess(pf.PID)
	if err != nil {
		return
	}

	// rebuild the console from the log file and resume tailing at its end
	history, offset := readTail(m.logPath(s.ID), historyLines)
	state := StateStarting
	for _, l := range history {
		if doneRe.MatchString(l) {
			state = StateRunning
		}
	}
	stdin, stdinErr := reopenStdin(m.meta(s.ID))

	i.mu.Lock()
	i.history = history
	i.state = state
	i.stdin = stdin
	i.stopCmd = stopCommand(s.Kind)
	i.kill = proc.Kill
	i.pid = pf.PID
	i.heapMB = max(s.MemoryMB, 256)
	i.done = make(chan struct{})
	i.adopted = true
	i.startedAt = pf.StartedAt
	i.proxyProtocol = pf.ProxyProtocol
	done := i.done
	i.mu.Unlock()
	if stdinErr != nil {
		i.note("Reconnected to the running server (pid %d). %s.", pf.PID, capitalizeFirst(stdinErr.Error()))
	} else {
		i.note("Reconnected to the running server (pid %d).", pf.PID)
	}
	m.log.Info("reconnected to running server", "server", s.Name, "pid", pf.PID)

	tailed := make(chan struct{})
	go m.tail(s.ID, i, offset, done, tailed)
	go func() {
		// not our child: poll until the process is gone
		for {
			time.Sleep(2 * time.Second)
			if tok, alive := procToken(pf.PID); !alive || (pf.Token != "" && tok != pf.Token) {
				m.exited(s, i, -1, nil, tailed)
				return
			}
		}
	}()
}

// exited cleans up after the process ended. code is -1 when unknown (adopted process).
func (m *Manager) exited(s *Server, i *instance, code int, err error, tailed chan struct{}) {
	i.mu.Lock()
	stopping := i.stopping
	if i.stdin != nil {
		i.stdin.Close()
	}
	i.stdin = nil
	i.kill = nil
	i.pid = 0
	i.container = ""
	close(i.done)
	i.mu.Unlock()
	// let the tail goroutine print the last lines first
	select {
	case <-tailed:
	case <-time.After(2 * time.Second):
	}
	_ = os.Remove(m.pidPath(s.ID))

	switch {
	case stopping || code == 0:
		i.note("Server stopped.")
		i.setState(StateStopped)
	case killedBySignal(err) != "":
		// SIGKILL from outside: the kernel's out-of-memory killer, or kill -9.
		// Java exits with a code on any signal it can handle (143 for SIGTERM).
		i.note("\x1b[31mServer crashed\x1b[0m (killed by signal %s).", killedBySignal(err))
		i.setState(StateCrashed)
		m.log.Warn("server killed", "server", s.Name, "signal", killedBySignal(err))
	case code == -1:
		i.note("The server process ended.")
		i.setState(StateStopped)
	default:
		i.note("\x1b[31mServer crashed\x1b[0m (exit code %d%s).", code, errSuffix(err))
		i.setState(StateCrashed)
		m.log.Warn("server crashed", "server", s.Name, "exit_code", code)
	}
}

// tail follows console.log from offset until done is closed and the file is drained.
func (m *Manager) tail(id string, i *instance, offset int64, done <-chan struct{}, tailed chan<- struct{}) {
	defer close(tailed)
	f, err := os.Open(m.logPath(id))
	if err != nil {
		return
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return
	}
	r := bufio.NewReaderSize(f, 64*1024)
	var partial []byte
	finishing := false
	for {
		chunk, err := r.ReadBytes('\n')
		if len(chunk) > 0 {
			partial = append(partial, chunk...)
			if partial[len(partial)-1] == '\n' {
				l := strings.TrimRight(string(partial), "\r\n")
				partial = partial[:0]
				i.line(l)
				if doneRe.MatchString(l) {
					i.mu.Lock()
					starting := i.state == StateStarting
					i.mu.Unlock()
					if starting {
						i.setState(StateRunning)
					}
				}
			}
		}
		if err == nil {
			continue
		}
		if finishing {
			if len(partial) > 0 {
				i.line(strings.TrimRight(string(partial), "\r\n"))
			}
			return
		}
		select {
		case <-done:
			finishing = true // one more pass to drain what is left
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// readTail returns the last n lines of a file and the file size.
func readTail(path string, n int) ([]string, int64) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, 0
	}
	size := int64(len(b))
	if end := bytes.LastIndexByte(b, '\n'); end >= 0 {
		// keep a trailing partial line for the tailer
		size = int64(end + 1)
		b = b[:end]
	} else {
		return nil, 0
	}
	lines := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, size
}

// killedBySignal names the signal that ended a child process ("9 (killed)"),
// or "" when it exited on its own.
func killedBySignal(err error) string {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return ""
	}
	ws, ok := ee.Sys().(interface {
		Signaled() bool
		Signal() syscall.Signal
	})
	if !ok || !ws.Signaled() {
		return ""
	}
	return fmt.Sprintf("%d (%s)", int(ws.Signal()), ws.Signal())
}

func errSuffix(err error) string {
	var ee *exec.ExitError
	if err == nil || errors.As(err, &ee) {
		return ""
	}
	return ", " + err.Error()
}

func capitalizeFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Stop asks the server to shut down; it is killed if it does not exit in time.
func (m *Manager) Stop(id string) error {
	i := m.inst(id)
	i.mu.Lock()
	if i.kill == nil {
		i.mu.Unlock()
		return ErrNotRunning
	}
	if i.stopping {
		i.mu.Unlock()
		return nil
	}
	i.stopping = true
	stdin, done, stopCmd := i.stdin, i.done, i.stopCmd
	i.mu.Unlock()
	i.setState(StateStopping)
	if stdin == nil {
		i.note("No console connection to this server, so it is killed instead of stopped gracefully.")
		return m.Kill(id)
	}
	i.note("Stopping…")
	if _, err := fmt.Fprint(stdin, stopCmd+"\n"); err != nil {
		i.note("Could not send %q (%v), killing it.", stopCmd, err)
		return m.Kill(id)
	}
	go func() {
		select {
		case <-done:
		case <-time.After(stopTimeout):
			i.note("Did not stop within %s, killing it.", stopTimeout)
			_ = m.Kill(id)
		}
	}()
	return nil
}

// Kill ends the process immediately.
func (m *Manager) Kill(id string) error {
	i := m.inst(id)
	i.mu.Lock()
	kill := i.kill
	announce := kill != nil && !i.stopping
	if kill != nil {
		i.stopping = true
	}
	i.mu.Unlock()
	if kill == nil {
		return ErrNotRunning
	}
	// subscribers (and notifications) tell a kill from the panel apart from
	// a process that ended on its own by this state
	if announce {
		i.setState(StateStopping)
	}
	return kill()
}

// Restart stops (if running) and starts again.
func (m *Manager) Restart(s *Server) error {
	if err := m.inst(s.ID).heldErr(); err != nil {
		return err
	}
	if st, _ := m.Status(s.ID); st == StateRunning || st == StateStarting {
		if err := m.Stop(s.ID); err != nil {
			return err
		}
		again := *s
		again.IgnoreMemory = true // it ran until now: a restart must not leave it down
		go func() {
			if m.wait(s.ID, stopTimeout+5*time.Second) {
				if err := m.Start(&again); err != nil {
					m.inst(s.ID).note("\x1b[31mRestart failed:\x1b[0m %v", err)
				}
			}
		}()
		return nil
	}
	return m.Start(s)
}

// wait blocks until the process exits or the timeout passes. Returns true if it exited.
func (m *Manager) wait(id string, d time.Duration) bool {
	i := m.inst(id)
	i.mu.Lock()
	done := i.done
	running := i.kill != nil
	i.mu.Unlock()
	if !running || done == nil {
		return true
	}
	deadline := time.After(d)
	select {
	case <-done:
	case <-deadline:
		return false
	}
	// exited() closes done before it settles the state (it lets the console drain
	// first); a Start in between would be refused as busy
	for {
		if st, _ := m.Status(id); st != StateStopping && st != StateRunning && st != StateStarting {
			return true
		}
		select {
		case <-deadline:
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Command writes a console command to the server. The console shows it as
// "> line".
func (m *Manager) Command(id, line string) error {
	return m.CommandEcho(id, line, "")
}

// CommandEcho writes a console command to the server and shows echo in the
// console instead of the command ("" = "> line"). The chat tab uses it so a
// message shows as chat, not as the tellraw JSON that carries it.
func (m *Manager) CommandEcho(id, line, echo string) error {
	line = strings.TrimSpace(strings.ReplaceAll(line, "\n", " "))
	if line == "" {
		return nil
	}
	if echo == "" {
		echo = "\x1b[38;2;148;157;148m> " + line + "\x1b[0m"
	}
	i := m.inst(id)
	i.mu.Lock()
	stdin := i.stdin
	running := i.kill != nil
	i.mu.Unlock()
	if !running {
		return ErrNotRunning
	}
	if stdin == nil {
		return errors.New("this server was reconnected after a panel restart and cannot receive commands on this OS; restart it to get the console back")
	}
	i.line(strings.ReplaceAll(echo, "\n", " "))
	_, err := fmt.Fprint(stdin, line+"\n")
	return err
}

// CanCommand reports whether console commands can be sent right now.
func (m *Manager) CanCommand(id string) bool {
	i := m.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.kill == nil || i.stdin != nil
}

// Delete stops the server and removes its files.
func (m *Manager) Delete(ctx context.Context, id string) error {
	if st, _ := m.Status(id); st == StateInstalling || m.Held(id) != "" {
		return ErrBusy
	}
	_ = m.Kill(id)
	m.wait(id, 10*time.Second)
	m.removeContainer(id)
	m.mu.Lock()
	delete(m.insts, id)
	m.mu.Unlock()
	_ = os.RemoveAll(m.meta(id))
	return os.RemoveAll(m.Dir(id))
}

// serverEnv is the environment of a native server: what Java and a shell need,
// not the panel's own variables (secrets passed as CRATERIUM_* or *_FILE, proxy
// credentials, the Docker host).
func serverEnv() []string {
	keep := []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "JAVA_HOME", "JAVA_TOOL_OPTIONS",
		// Windows
		"SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT", "TEMP", "TMP", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "ProgramData", "NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE"}
	var env []string
	for _, k := range keep {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}
