package serverrt

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Images of Docker servers (and the panel's Geyser) are pulled on install;
// a start uses the local copy. When Craterium last pulled an image more than
// ImageMaxAge ago, a start still uses the local copy at once and pulls the
// image again in the background, so the next start gets Java patches. A
// registry that cannot be reached never delays a start: the pull fails in the
// background and is tried again after imageRetry.
//
// An image that is missing locally must be pulled before the start. When
// such a pull failed (our own images are not published yet, or the registry
// is down), starts within imageRetry skip it and use the fallback image at
// once instead of asking the registry again.

const (
	// DefaultImageMaxAge is how old a pulled image may get before a start
	// refreshes it (local_node.image_refresh_days).
	DefaultImageMaxAge = 7 * 24 * time.Hour
	imageRetry         = 6 * time.Hour
	imagePullTimeout   = 15 * time.Minute
	// imageRefreshDelay keeps the download and unpacking of an image away
	// from the start that asked for it: together they strain a small host.
	imageRefreshDelay = 5 * time.Minute
	imagesFile         = "images.json"
)

// imageState remembers when each image was last pulled (persisted in the run
// folder) and which pulls failed recently (in memory).
type imageState struct {
	mu       sync.Mutex
	loaded   bool
	pulled   map[string]time.Time
	failed   map[string]time.Time
	inflight map[string]bool
}

// SetImageMaxAge sets how old a pulled image may get before a start refreshes
// it in the background; 0 turns the refresh off.
func (m *Manager) SetImageMaxAge(d time.Duration) {
	m.mu.Lock()
	m.imageMaxAge = d
	m.mu.Unlock()
}

func (m *Manager) imgMaxAge() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.imageMaxAge
}

func (m *Manager) imagesPath() string { return filepath.Join(m.runDir, imagesFile) }

// load reads the pull times once; the caller holds st.mu.
func (m *Manager) loadImages() {
	st := &m.images
	if st.loaded {
		return
	}
	st.loaded = true
	st.pulled, st.failed, st.inflight = map[string]time.Time{}, map[string]time.Time{}, map[string]bool{}
	if b, err := os.ReadFile(m.imagesPath()); err == nil {
		_ = json.Unmarshal(b, &st.pulled)
	}
}

// pulledImage records a successful pull.
func (m *Manager) pulledImage(ref string) {
	st := &m.images
	st.mu.Lock()
	defer st.mu.Unlock()
	m.loadImages()
	st.pulled[ref] = m.clock()
	delete(st.failed, ref)
	if b, err := json.Marshal(st.pulled); err == nil {
		tmp := m.imagesPath() + ".tmp"
		if os.WriteFile(tmp, b, 0o600) == nil {
			_ = os.Rename(tmp, m.imagesPath())
		}
	}
}

// pullFailed records a failed pull, so starts do not wait for it again soon.
func (m *Manager) pullFailed(ref string) {
	st := &m.images
	st.mu.Lock()
	defer st.mu.Unlock()
	m.loadImages()
	st.failed[ref] = m.clock()
}

// recentlyFailed reports whether pulling ref failed within imageRetry.
func (m *Manager) recentlyFailed(ref string) bool {
	st := &m.images
	st.mu.Lock()
	defer st.mu.Unlock()
	m.loadImages()
	at, ok := st.failed[ref]
	return ok && m.clock().Sub(at) < imageRetry
}

// imageStale reports whether a local image should be refreshed: Craterium
// pulled it longer than the max age ago, or never (an image from before this
// was recorded). It reserves the refresh, so one runs per image at a time.
func (m *Manager) imageStale(ref string) bool {
	maxAge := m.imgMaxAge()
	if maxAge <= 0 || strings.Contains(ref, "@") { // a digest never changes
		return false
	}
	st := &m.images
	st.mu.Lock()
	defer st.mu.Unlock()
	m.loadImages()
	now := m.clock()
	if st.inflight[ref] {
		return false
	}
	if at, ok := st.failed[ref]; ok && now.Sub(at) < imageRetry {
		return false
	}
	if at, ok := st.pulled[ref]; ok && now.Sub(at) < maxAge {
		return false
	}
	st.inflight[ref] = true
	return true
}

// refreshImage pulls ref in the background; the start that asked goes on
// with the local copy.
func (m *Manager) refreshImage(ref string, note func(format string, a ...any)) {
	dc, _ := m.dockerClient()
	if dc == nil {
		m.images.mu.Lock()
		delete(m.images.inflight, ref)
		m.images.mu.Unlock()
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			m.images.mu.Lock()
			delete(m.images.inflight, ref)
			m.images.mu.Unlock()
		}()
		time.Sleep(m.imageDelay)
		if m.memoryLow() {
			m.log.Info("image refresh skipped: little free RAM", "image", ref)
			return // the next start asks again
		}
		ctx, cancel := context.WithTimeout(context.Background(), imagePullTimeout)
		defer cancel()
		newer := false
		err := dc.Pull(ctx, ref, func(line string) {
			if strings.Contains(line, "Downloaded newer image") {
				newer = true
			}
		})
		if err != nil {
			m.pullFailed(ref)
			m.log.Warn("image refresh failed; the local copy is used", "image", ref, "err", err)
			note("Could not check %s for updates (%v); using the local copy.", ref, err)
			return
		}
		m.pulledImage(ref)
		if newer {
			m.log.Info("image refreshed", "image", ref)
			note("Pulled a newer %s in the background; the next start uses it.", ref)
		}
	}()
	if m.imageRefreshed != nil {
		m.imageRefreshed(done)
	}
}

func (m *Manager) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}
