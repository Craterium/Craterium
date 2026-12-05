package backup

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

type fakeQuota struct {
	mu      sync.Mutex
	refuse  bool
	asked   []int64
	changed []string
}

func (q *fakeQuota) CheckRestore(_ context.Context, _ *store.Server, unpacked, packed int64) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.asked = append(q.asked, unpacked, packed)
	if q.refuse {
		return errors.New("This backup holds 2 GB, more than the server's disk quota of 1 GB")
	}
	return nil
}

func (q *fakeQuota) Changed(id string) {
	q.mu.Lock()
	q.changed = append(q.changed, id)
	q.mu.Unlock()
}

func TestRestoreChecksQuota(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{Note: "good state"})
	q := &fakeQuota{refuse: true}
	e.svc.Quota = q

	err := e.svc.StartRestore(e.srv, b, "")
	var refusal Refusal
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "disk quota") {
		t.Fatalf("restore over the quota: %v", err)
	}
	if len(q.asked) != 2 || q.asked[1] != b.Size {
		t.Fatalf("asked %v", q.asked)
	}
	if e.svc.Current(e.srv.ID) != nil {
		t.Fatal("a refused restore left an operation behind")
	}

	q.refuse = false
	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.changed) != 1 || q.changed[0] != e.srv.ID {
		t.Fatalf("changed %v", q.changed)
	}
}
