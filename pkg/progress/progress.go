// Package progress reports how far a long job is (bytes or entries done of a
// total), at a rate a browser and a node link can carry. The code doing the
// work (pkg/backupfs, pkg/s3, downloads, Docker pulls) finds a reporter in its
// context and feeds a Meter; whoever started the job (the panel's backup
// service, an agent's call handler) puts the reporter there and passes the
// values on: into a polled task, a server event, or an agent notification.
//
// Nothing here is required: without a reporter in the context the meters do
// nothing, so callers that do not care (tests, older code paths) pay nothing.
package progress

import (
	"context"
	"io"
	"sync"
	"time"
)

// Units of Progress.Done and Total.
const (
	Bytes   = "bytes"
	Entries = "entries"
)

// Every is the shortest gap between two reports of one meter.
const Every = 250 * time.Millisecond

// Progress is one report. Total 0 means unknown (an indeterminate bar).
type Progress struct {
	// Label says what is being done, short ("Archiving", "Downloading paper.jar").
	Label string `json:"label,omitempty"`
	Done  int64  `json:"done"`
	Total int64  `json:"total"`
	Unit  string `json:"unit"`
	// Rate is the smoothed speed in units per second (0 = not known yet),
	// for an ETA.
	Rate float64 `json:"rate,omitempty"`
}

// Fraction is Done/Total between 0 and 1, or -1 when the total is unknown.
func (p Progress) Fraction() float64 {
	if p.Total <= 0 {
		return -1
	}
	f := float64(p.Done) / float64(p.Total)
	return min(max(f, 0), 1)
}

// Func receives reports. It must not block for long: it runs on the worker.
type Func func(Progress)

type ctxKey struct{}

// With returns a context whose work reports to fn. A nil fn removes the
// reporter (work below a step that reports itself).
func With(ctx context.Context, fn Func) context.Context {
	return context.WithValue(ctx, ctxKey{}, fn)
}

// From returns the context's reporter, or nil.
func From(ctx context.Context) Func {
	fn, _ := ctx.Value(ctxKey{}).(Func)
	return fn
}

// Meter counts work and reports at most every Every (plus the first and the
// final report), with a smoothed rate. It is safe for concurrent use. A Meter
// with a nil Func only counts.
type Meter struct {
	mu    sync.Mutex
	fn    Func
	every time.Duration
	now   func() time.Time
	p     Progress

	last     time.Time // of the last report
	sentOnce bool
	urgent   bool      // the label changed: report at the next chance
	rateAt   time.Time // of the last rate sample
	rateDone int64
}

// New returns a meter for total (0 = unknown) units, reporting to fn.
func New(fn Func, label, unit string, total int64) *Meter {
	return &Meter{fn: fn, every: Every, now: time.Now, p: Progress{Label: label, Unit: unit, Total: max(total, 0)}}
}

// FromContext is New with the context's reporter.
func FromContext(ctx context.Context, label, unit string, total int64) *Meter {
	return New(From(ctx), label, unit, total)
}

// Active reports whether anyone listens.
func (m *Meter) Active() bool { return m != nil && m.fn != nil }

// Add counts n more units.
func (m *Meter) Add(n int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.p.Done += n
	m.maybe(false)
}

// Set sets the units done so far.
func (m *Meter) Set(done int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.p.Done = done
	m.maybe(false)
}

// SetTotal changes the total (0 = unknown) and reports at the next chance.
func (m *Meter) SetTotal(total int64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.p.Total = max(total, 0)
	m.mu.Unlock()
}

// SetLabel changes the label; the next Add or Set reports at once.
func (m *Meter) SetLabel(label string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.p.Label != label {
		m.p.Label, m.urgent = label, true
	}
	m.mu.Unlock()
}

// Finish reports the final state at once (Done raised to Total when known).
func (m *Meter) Finish() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.p.Total > 0 && m.p.Done < m.p.Total {
		m.p.Done = m.p.Total
	}
	m.maybe(true)
}

// Flush reports the current state at once.
func (m *Meter) Flush() {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.maybe(true)
}

// Snapshot returns the current state.
func (m *Meter) Snapshot() Progress {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.p
}

// maybe is called with m.mu held and releases it.
func (m *Meter) maybe(force bool) {
	now := m.now()
	m.sampleRate(now)
	if m.fn == nil || (!force && !m.urgent && m.sentOnce && now.Sub(m.last) < m.every) {
		m.mu.Unlock()
		return
	}
	m.last, m.sentOnce, m.urgent = now, true, false
	p := m.p
	fn := m.fn
	m.mu.Unlock()
	fn(p)
}

// sampleRate updates the smoothed rate about once a second.
func (m *Meter) sampleRate(now time.Time) {
	if m.rateAt.IsZero() {
		m.rateAt, m.rateDone = now, m.p.Done
		return
	}
	dt := now.Sub(m.rateAt).Seconds()
	if dt < 1 {
		return
	}
	r := float64(m.p.Done-m.rateDone) / dt
	if r < 0 {
		r = 0
	}
	if m.p.Rate == 0 {
		m.p.Rate = r
	} else {
		m.p.Rate = 0.7*m.p.Rate + 0.3*r
	}
	m.rateAt, m.rateDone = now, m.p.Done
}

// Reader counts what is read through r.
func (m *Meter) Reader(r io.Reader) io.Reader { return &reader{r: r, m: m} }

// Writer counts what is written through w.
func (m *Meter) Writer(w io.Writer) io.Writer { return &writer{w: w, m: m} }

type reader struct {
	r io.Reader
	m *Meter
}

func (r *reader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 {
		r.m.Add(int64(n))
	}
	return n, err
}

type writer struct {
	w io.Writer
	m *Meter
}

func (w *writer) Write(p []byte) (int, error) {
	n, err := w.w.Write(p)
	if n > 0 {
		w.m.Add(int64(n))
	}
	return n, err
}

// Throttle wraps fn so it passes on at most one report every d, plus any
// report whose label changed and any report that finishes (Done >= Total > 0).
// A dropped report is not lost for good: the next one carries newer values.
// Use it where reports from several sources meet (a Docker pull's layers).
func Throttle(fn Func, d time.Duration) Func {
	if fn == nil {
		return nil
	}
	var mu sync.Mutex
	var last time.Time
	var label string
	sent := false
	return func(p Progress) {
		mu.Lock()
		now := time.Now()
		final := p.Total > 0 && p.Done >= p.Total
		if sent && p.Label == label && !final && now.Sub(last) < d {
			mu.Unlock()
			return
		}
		sent, last, label = true, now, p.Label
		mu.Unlock()
		fn(p)
	}
}
