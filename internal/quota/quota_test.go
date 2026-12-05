package quota

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const mb = 1 << 20

type fakeServers struct{ list []*store.Server }

func (f *fakeServers) Servers(context.Context) ([]*store.Server, error) { return f.list, nil }
func (f *fakeServers) Server(_ context.Context, id string) (*store.Server, error) {
	for _, v := range f.list {
		if v.ID == id {
			return v, nil
		}
	}
	return nil, store.ErrNotFound
}

// fakeNode measures from a map and records stops and console notes.
type fakeNode struct {
	mu      sync.Mutex
	sizes   map[string]int64
	err     error
	state   serverrt.State
	stopped []string
	notes   []string
	walks   atomic.Int32
	active  atomic.Int32
	maxPar  atomic.Int32
	delay   time.Duration
}

func (n *fakeNode) ServerSize(ctx context.Context, id string) (int64, error) {
	n.walks.Add(1)
	cur := n.active.Add(1)
	defer n.active.Add(-1)
	for {
		m := n.maxPar.Load()
		if cur <= m || n.maxPar.CompareAndSwap(m, cur) {
			break
		}
	}
	if n.delay > 0 {
		time.Sleep(n.delay)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return 0, n.err
	}
	return n.sizes[id], nil
}

func (n *fakeNode) set(id string, size int64) {
	n.mu.Lock()
	n.sizes[id] = size
	n.mu.Unlock()
}

func (n *fakeNode) Status(string) (serverrt.State, time.Time) { return n.state, time.Time{} }
func (n *fakeNode) Stop(id string) error {
	n.mu.Lock()
	n.stopped = append(n.stopped, id)
	n.mu.Unlock()
	return nil
}
func (n *fakeNode) Note(_ string, format string, _ ...any) {
	n.mu.Lock()
	n.notes = append(n.notes, format)
	n.mu.Unlock()
}

// nodeOnly is a node that cannot measure (an older agent).
type nodeOnly struct{ *fakeNode }

func (n nodeOnly) ServerSize() {}

type env struct {
	svc  *Service
	node *fakeNode
	v    *store.Server
	bus  *notify.Bus
	now  time.Time
}

func newEnv(t *testing.T, quotaMB int) *env {
	t.Helper()
	e := &env{
		node: &fakeNode{sizes: map[string]int64{}, state: serverrt.StateRunning},
		v:    &store.Server{ID: "s1", NodeID: "n1", Name: "Survival", InstallState: store.InstallInstalled, DiskQuotaMB: quotaMB},
		bus:  notify.NewBus(64),
		now:  time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
	}
	e.svc = New(&fakeServers{list: []*store.Server{e.v}}, func(string) Node { return e.node }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	e.svc.Notify = e.bus
	e.svc.now = func() time.Time { return e.now }
	return e
}

func (e *env) events() []notify.Event {
	var out []notify.Event
	for {
		select {
		case ev := <-e.bus.Events():
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestReserveCountsWritesUntilTheNextMeasurement(t *testing.T) {
	e := newEnv(t, 100)
	e.node.set("s1", 60*mb)
	ctx := context.Background()

	// the first check measures
	r1, err := e.svc.Reserve(ctx, e.v, 30*mb)
	if err != nil || r1 == nil {
		t.Fatalf("reserve 30 MB of 40 left: %v", err)
	}
	if e.node.walks.Load() != 1 {
		t.Fatalf("walks = %d", e.node.walks.Load())
	}
	// a second write at the same time sees the first one's reservation
	var qe *Error
	if _, err := e.svc.Reserve(ctx, e.v, 20*mb); !errors.As(err, &qe) || qe.Used != 90*mb || qe.Need != 20*mb {
		t.Fatalf("second reserve: %v", err)
	}
	if !strings.Contains(qe.Error(), "90.0 MB of 100.0 MB used, 10.0 MB left") {
		t.Fatalf("message: %s", qe.Error())
	}
	// the first write failed: its space is free again
	r1.Done(0)
	if _, err := e.svc.Reserve(ctx, e.v, 20*mb); err != nil {
		t.Fatal(err)
	}
	// no further walk for checks
	if e.node.walks.Load() != 1 {
		t.Fatalf("checks walked again: %d", e.node.walks.Load())
	}
	if st := e.svc.Status(e.v); st.UsedBytes != 80*mb || st.State != StateOK {
		t.Fatalf("status %+v", st)
	}
	// a new measurement replaces the estimate
	e.node.set("s1", 85*mb)
	e.now = e.now.Add(time.Minute)
	e.svc.Refresh(ctx, e.v)
	if st := e.svc.Status(e.v); st.UsedBytes != 85*mb || st.State != StateOK {
		t.Fatalf("after refresh %+v", st)
	}
	e.node.set("s1", 95*mb)
	e.now = e.now.Add(time.Minute)
	if st := e.svc.Refresh(ctx, e.v); st.State != StateWarning {
		t.Fatalf("95%% should warn: %+v", st)
	}
}

func TestNoQuotaOrUnknownUsageAllowsEverything(t *testing.T) {
	e := newEnv(t, 0)
	ctx := context.Background()
	if r, err := e.svc.Reserve(ctx, e.v, 1<<40); err != nil || r != nil {
		t.Fatalf("unlimited: %v %v", r, err)
	}
	if _, ok := e.svc.Left(ctx, e.v); ok {
		t.Fatal("unlimited has no Left")
	}
	if e.node.walks.Load() != 0 {
		t.Fatal("unlimited servers are not measured on writes")
	}

	// an agent without disk.usage: unknown, nothing refused, not asked again on every write
	e.v.DiskQuotaMB = 10
	e.node.err = backupfs.ErrSizeUnknown
	if r, err := e.svc.Reserve(ctx, e.v, 1<<30); err != nil || r != nil {
		t.Fatalf("unknown: %v %v", r, err)
	}
	if err := e.svc.CheckStart(ctx, e.v); err != nil {
		t.Fatal(err)
	}
	if e.node.walks.Load() != 1 {
		t.Fatalf("an unsupported node is asked once per retry period, got %d walks", e.node.walks.Load())
	}
	st := e.svc.Status(e.v)
	if st.UsedBytes != -1 || st.State != StateUnknown || !strings.Contains(st.Note, "Update the agent") {
		t.Fatalf("status %+v", st)
	}

	// a node without Sizer at all
	e2 := newEnv(t, 10)
	e2.svc.node = func(string) Node { return nodeOnly{e2.node} }
	if err := e2.svc.Grow("s1", 10*mb, 1<<30); err != nil {
		t.Fatal(err)
	}
	if st := e2.svc.Refresh(ctx, e2.v); st.State != StateUnknown {
		t.Fatalf("%+v", st)
	}
}

func TestLeftAndGrow(t *testing.T) {
	e := newEnv(t, 100)
	e.node.set("s1", 70*mb)
	ctx := context.Background()
	if left, ok := e.svc.Left(ctx, e.v); !ok || left != 30*mb {
		t.Fatalf("left %d %v", left, ok)
	}
	// SFTP writes chunk by chunk
	for range 29 {
		if err := e.svc.Grow("s1", e.v.DiskQuotaBytes(), mb); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.svc.Grow("s1", e.v.DiskQuotaBytes(), 2*mb); err == nil {
		t.Fatal("grow past the quota")
	}
	e.svc.Added("s1", 5*mb) // an extract that wrote up to what was left
	if left, _ := e.svc.Left(ctx, e.v); left != -4*mb {
		t.Fatalf("left %d", left/mb)
	}
}

func TestCheckStartMeasuresAgainBeforeRefusing(t *testing.T) {
	e := newEnv(t, 100)
	e.node.state = serverrt.StateStopped
	e.node.set("s1", 120*mb)
	ctx := context.Background()
	var qe *Error
	if err := e.svc.CheckStart(ctx, e.v); !errors.As(err, &qe) || !qe.Start {
		t.Fatalf("over quota: %v", err)
	}
	if !strings.Contains(qe.Error(), "over its disk quota: its folder holds 120.0 MB of 100.0 MB") {
		t.Fatal(qe.Error())
	}
	// files deleted over SFTP: the next start measures again (the last walk is old)
	e.node.set("s1", 50*mb)
	e.now = e.now.Add(time.Minute)
	if err := e.svc.CheckStart(ctx, e.v); err != nil {
		t.Fatalf("after cleanup: %v", err)
	}
	// unknown usage never blocks a start
	e.node.err = errors.New("disk on fire")
	e.svc.Changed("s1")
	e.node.set("s1", 500*mb)
	if err := e.svc.CheckStart(ctx, e.v); err != nil {
		t.Fatalf("failed measurement, last known usage is fine: %v", err)
	}
}

func TestCheckRestore(t *testing.T) {
	e := newEnv(t, 100)
	ctx := context.Background()
	if err := e.svc.CheckRestore(ctx, e.v, 90*mb, 30*mb); err != nil {
		t.Fatal(err)
	}
	var qe *Error
	if err := e.svc.CheckRestore(ctx, e.v, 120*mb, 30*mb); !errors.As(err, &qe) || !qe.Restore {
		t.Fatalf("too big: %v", err)
	}
	// unpacked size unknown: the archive is a lower bound
	if err := e.svc.CheckRestore(ctx, e.v, 0, 101*mb); err == nil {
		t.Fatal("packed size over the quota")
	}
	if err := e.svc.CheckRestore(ctx, e.v, 0, 80*mb); err != nil {
		t.Fatal(err)
	}
	e.v.DiskQuotaMB = 0
	if err := e.svc.CheckRestore(ctx, e.v, 1<<40, 0); err != nil {
		t.Fatal(err)
	}
}

func TestGrowthNotifiesAndStopsAfterGrace(t *testing.T) {
	e := newEnv(t, 100)
	e.v.DiskStopMinutes = 10
	ctx := context.Background()

	e.node.set("s1", 50*mb)
	e.svc.Refresh(ctx, e.v)
	if evs := e.events(); len(evs) != 0 {
		t.Fatalf("under the threshold: %v", evs)
	}
	// the world grows past 90 %
	e.now = e.now.Add(time.Minute)
	e.node.set("s1", 92*mb)
	e.svc.Refresh(ctx, e.v)
	evs := e.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerDiskWarning || evs[0].ServerID != "s1" {
		t.Fatalf("warning: %+v", evs)
	}
	// once only
	e.now = e.now.Add(time.Minute)
	e.svc.Refresh(ctx, e.v)
	if evs := e.events(); len(evs) != 0 {
		t.Fatalf("warned twice: %v", evs)
	}
	// over the quota: notified, not stopped yet
	e.now = e.now.Add(time.Minute)
	e.node.set("s1", 110*mb)
	st := e.svc.Refresh(ctx, e.v)
	evs = e.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerDiskOver || !strings.Contains(evs[0].Message, "stopped after 10 minutes") {
		t.Fatalf("over: %+v", evs)
	}
	if st.State != StateOver || st.StopAt == nil || !st.StopAt.Equal(e.now.Add(10*time.Minute)) {
		t.Fatalf("status %+v", st)
	}
	if len(e.node.stopped) != 0 {
		t.Fatal("stopped before the grace ended")
	}
	// grace over, still over: stopped once
	e.now = e.now.Add(11 * time.Minute)
	e.svc.Refresh(ctx, e.v)
	e.now = e.now.Add(time.Minute)
	e.svc.Refresh(ctx, e.v)
	if len(e.node.stopped) != 1 {
		t.Fatalf("stops: %v", e.node.stopped)
	}
	evs = e.events()
	if len(evs) != 1 || evs[0].Type != notify.ServerDiskOver || evs[0].Key != "stopped" {
		t.Fatalf("stop event: %+v", evs)
	}
	// cleaned up below the threshold: everything re-arms
	e.now = e.now.Add(time.Minute)
	e.node.set("s1", 40*mb)
	if st := e.svc.Refresh(ctx, e.v); st.State != StateOK || st.OverSince != nil {
		t.Fatalf("%+v", st)
	}
	e.now = e.now.Add(time.Minute)
	e.node.set("s1", 95*mb)
	e.svc.Refresh(ctx, e.v)
	if evs := e.events(); len(evs) != 1 || evs[0].Type != notify.ServerDiskWarning {
		t.Fatalf("re-armed warning: %+v", evs)
	}
}

func TestNoStopWithoutGraceSetting(t *testing.T) {
	e := newEnv(t, 100)
	ctx := context.Background()
	e.node.set("s1", 200*mb)
	e.svc.Refresh(ctx, e.v)
	for range 5 {
		e.now = e.now.Add(time.Hour)
		e.svc.Refresh(ctx, e.v)
	}
	if len(e.node.stopped) != 0 {
		t.Fatal("stopped although stopping is off")
	}
	if st := e.svc.Status(e.v); st.StopAt != nil || st.OverSince == nil {
		t.Fatalf("%+v", st)
	}
}

func TestSweepSchedulesWalks(t *testing.T) {
	e := newEnv(t, 100)
	e.node.delay = 20 * time.Millisecond
	free := &store.Server{ID: "s2", NodeID: "n1", InstallState: store.InstallInstalled}
	pending := &store.Server{ID: "s3", NodeID: "n1", InstallState: store.InstallPending}
	e.svc.st = &fakeServers{list: []*store.Server{e.v, free, pending}}
	e.node.set("s1", 10*mb)
	e.node.set("s2", 10*mb)
	ctx := context.Background()

	waitIdle := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			e.svc.mu.Lock()
			busy := len(e.svc.workers) > 0
			e.svc.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("workers did not finish")
	}
	e.svc.Sweep(ctx)
	waitIdle()
	if w := e.node.walks.Load(); w != 2 {
		t.Fatalf("first sweep walks %d, want 2 (pending servers have no folder)", w)
	}
	if e.node.maxPar.Load() != 1 {
		t.Fatalf("walks on one node ran in parallel: %d", e.node.maxPar.Load())
	}
	// nothing due a minute later
	e.now = e.now.Add(time.Minute)
	e.svc.Sweep(ctx)
	waitIdle()
	if w := e.node.walks.Load(); w != 2 {
		t.Fatalf("walks %d", w)
	}
	// the quota server is due after its interval, the other one is not
	e.now = e.now.Add(DefaultInterval)
	e.svc.Sweep(ctx)
	waitIdle()
	if w := e.node.walks.Load(); w != 3 {
		t.Fatalf("walks %d", w)
	}
	// near the quota and running: every 2 minutes
	e.node.set("s1", 95*mb)
	e.svc.Changed("s1")
	e.now = e.now.Add(time.Minute)
	e.svc.Sweep(ctx)
	waitIdle()
	e.now = e.now.Add(nearInterval)
	e.svc.Sweep(ctx)
	waitIdle()
	if w := e.node.walks.Load(); w != 5 {
		t.Fatalf("walks %d", w)
	}
	// unlimited servers every 30 minutes
	e.now = e.now.Add(idleInterval)
	e.svc.Sweep(ctx)
	waitIdle()
	if st := e.svc.Status(free); st.UsedBytes != 10*mb || st.QuotaBytes != 0 || st.State != StateOK {
		t.Fatalf("unlimited server status %+v", st)
	}
	// deleted servers are forgotten
	e.svc.st = &fakeServers{list: []*store.Server{e.v}}
	e.svc.Sweep(ctx)
	waitIdle()
	e.svc.mu.Lock()
	_, kept := e.svc.entries["s2"]
	e.svc.mu.Unlock()
	if kept {
		t.Fatal("entry of a deleted server kept")
	}
}

func TestConcurrentChecksShareOneWalk(t *testing.T) {
	e := newEnv(t, 100)
	e.node.delay = 50 * time.Millisecond
	e.node.set("s1", 10*mb)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := e.svc.Reserve(context.Background(), e.v, mb); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if w := e.node.walks.Load(); w != 1 {
		t.Fatalf("walks %d", w)
	}
	if st := e.svc.Status(e.v); st.UsedBytes != 18*mb {
		t.Fatalf("used %d MB", st.UsedBytes/mb)
	}
}

func TestParseMountinfo(t *testing.T) {
	const info = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw,errors=remount-ro
30 22 8:17 / /srv rw,relatime shared:2 - xfs /dev/sdb1 rw,attr2,inode64,prjquota
31 30 8:33 / /srv/other\040dir rw,relatime - ext4 /dev/sdc1 rw
`
	cases := []struct {
		path string
		want FSInfo
	}{
		{"/srv/craterium/servers", FSInfo{Type: "xfs", Mount: "/srv", ProjectQuota: true, Capable: true}},
		{"/home/mc", FSInfo{Type: "ext4", Mount: "/", Capable: true}},
		{"/srv/other dir/x", FSInfo{Type: "ext4", Mount: "/srv/other dir", Capable: true}},
		{"/srvx", FSInfo{Type: "ext4", Mount: "/", Capable: true}},
	}
	for _, c := range cases {
		if got := parseMountinfo(strings.NewReader(info), c.path); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.path, got, c.want)
		}
	}
	if got := parseMountinfo(strings.NewReader("9 1 0:5 / /data rw - zfs tank rw\n"), "/data/s"); got.Capable || got.ProjectQuota || got.Type != "zfs" {
		t.Errorf("zfs: %+v", got)
	}
}
