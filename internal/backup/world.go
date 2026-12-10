package backup

import (
	"context"

	"github.com/Craterium/Craterium/internal/store"
)

// WorldTask runs fn, a change to the server's worlds (the Worlds tab), while
// no backup, restore or other task runs for the server. With note set, a
// safety backup of the whole server folder is taken first, and fn does not
// run if it fails. It returns the safety backup (nil without note). It fails
// with ErrBusy while another task runs. The caller keeps the server from
// starting (Hold) and checks that it is stopped where that matters.
func (s *Service) WorldTask(ctx context.Context, srv *store.Server, note, by string, fn func(ctx context.Context) error) (*store.Backup, error) {
	n, err := s.node(srv.NodeID)
	if err != nil {
		return nil, err
	}
	unlock, err := s.TryLock(srv.ID, Operation{Kind: "world", Step: "preparing"})
	if err != nil {
		return nil, err
	}
	defer unlock()
	var b *store.Backup
	if note != "" {
		s.SetStep(srv.ID, "safety")
		req := Request{Server: srv, Kind: store.BackupSafety, Note: note, CreatedBy: by}
		b, err = s.begin(ctx, n, req)
		if err == nil {
			err = s.run(ctx, n, req, b)
		}
		if err != nil {
			return nil, Refusal("the backup failed, so nothing was changed: " + err.Error())
		}
	}
	s.SetStep(srv.ID, "worlds")
	return b, fn(s.tracked(ctx, srv.ID))
}
