package serverrt

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/Craterium/Craterium/pkg/progress"
)

// ImportJob brings an existing server's files into a new server folder.
type ImportJob struct {
	// Copy fills dst (the new, empty server folder) and reports progress. It
	// returns a one-line summary for the log.
	Copy func(ctx context.Context, dst *os.Root, progress func(bytes int64, files int)) (string, error)
	// Total is the expected size in bytes (0 = unknown), for the progress bar.
	Total int64
	// Fresh downloads a new jar of s.Software/s.MCVersion after the copy (the
	// normal install, which keeps every other file); otherwise Launch is used.
	Fresh      bool
	Launch     Launch
	AcceptEULA bool
	// Done runs when the job ends either way (e.g. removes an upload).
	Done func(err error)
}

// Import copies an existing server into s's folder in the background, with
// steps on the install screen. The server must be new: its folder is created
// here and must not exist yet.
func (m *Manager) Import(s *Server, job ImportJob) error {
	i := m.inst(s.ID)
	i.mu.Lock()
	if i.state == StateRunning || i.state == StateStarting || i.state == StateStopping || i.state == StateInstalling || i.held != "" {
		i.mu.Unlock()
		return ErrBusy
	}
	i.mu.Unlock()
	dir := m.Dir(s.ID)
	if err := os.MkdirAll(m.dir, 0o750); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		return fmt.Errorf("server folder: %w", err)
	}
	steps := []InstallStep{
		{ID: "copy", Label: "Copy the files", Status: "pending", Progress: -1},
		{ID: "configure", Label: "Write eula.txt and server.properties", Status: "pending", Progress: -1},
	}
	if s.Kind == "proxy" {
		steps[1].Label = "Check the configuration"
	}
	if job.Fresh {
		steps = append(steps, InstallStep{ID: "fresh", Label: "Download a fresh jar", Status: "pending", Progress: -1})
	}
	i.resetSteps(steps)
	i.setState(StateInstalling)
	_ = m.st.SetInstallState(context.Background(), s.ID, InstallInstalling)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
		defer cancel()
		err := m.runImport(ctx, i, s, job)
		if job.Done != nil {
			job.Done(err)
		}
		if err != nil {
			i.mu.Lock()
			for k := range i.install {
				if i.install[k].Status == "active" {
					i.install[k].Status = "failed"
					i.install[k].Detail = err.Error()
				}
			}
			i.emit(Event{Type: "install", Install: append([]InstallStep(nil), i.install...)})
			i.mu.Unlock()
			i.note("\x1b[31mImport failed:\x1b[0m %v", err)
			_ = m.st.SetInstallResult(context.Background(), s.ID, InstallFailed, "Import failed: "+err.Error(), s.MCVersion, s.Build, s.JavaMajor, s.Launch)
			i.setState(StateFailed)
			m.log.Warn("import failed", "server", s.Name, "err", err)
			return
		}
		if job.Fresh {
			// the normal install downloads the jar next to the copied files and
			// writes the result; it shows its own steps
			i.setState(StateStopped)
			m.Install(s, job.AcceptEULA)
			return
		}
		launch, _ := json.Marshal(job.Launch)
		_ = m.st.SetInstallResult(context.Background(), s.ID, InstallInstalled, "", s.MCVersion, s.Build, s.JavaMajor, string(launch))
		i.note("Imported %s %s. Press Start.", s.Software, s.MCVersion)
		i.setState(StateStopped)
	}()
	return nil
}

func (m *Manager) runImport(ctx context.Context, i *instance, s *Server, job ImportJob) error {
	dir := m.Dir(s.ID)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	i.step("copy", "active", "", progressOf(0, job.Total))
	i.note("Copying the files of %s into %s", s.Name, dir)
	lastPct := -1
	var files atomic.Int64
	meter := progress.New(func(p progress.Progress) {
		n := p.Done
		detail := fmt.Sprintf("%d files", files.Load()) // bytes and ETA travel in Done/Total/Rate
		if job.Total > 0 {
			if pct := int(float64(n) / float64(job.Total) * 100); pct/25 != lastPct/25 {
				lastPct = pct
				i.note("Copying… %d%%", min(pct, 100))
			}
		}
		i.stepProgress("copy", detail, p)
	}, "Copying", progress.Bytes, job.Total)
	summary, err := job.Copy(ctx, root, func(n int64, f int) {
		files.Store(int64(f))
		meter.Set(n)
	})
	if err != nil {
		return err
	}
	i.note("%s", summary)
	i.step("copy", "done", summary, 1)

	i.step("configure", "active", "", -1)
	if s.Kind == "proxy" {
		i.step("configure", "done", "The port is set when it starts", -1)
		return nil
	}
	if err := writeEULA(dir, job.AcceptEULA); err != nil {
		return err
	}
	bind := m.bindLocal(s)
	props := m.managedProps(dir, s.Port, bind)
	if !bind {
		// the old host's address (a LAN IP, 0.0.0.0) means nothing here
		props["server-ip"] = ""
	}
	if readProperty(dir, "enable-query") == "true" {
		// query listens on UDP; the default 25565 is the panel's proxy port
		props["query.port"] = fmt.Sprint(s.Port)
	}
	if err := ensureProperties(dir, props); err != nil {
		return err
	}
	detail := fmt.Sprintf("EULA accepted, port %d", s.Port)
	if readProperty(dir, "enable-rcon") == "true" {
		detail += "; RCON stays on port " + readProperty(dir, "rcon.port")
	}
	i.step("configure", "done", detail, -1)
	return nil
}

func progressOf(n, total int64) float64 {
	if total <= 0 {
		return -1
	}
	return min(float64(n)/float64(total), 1)
}
