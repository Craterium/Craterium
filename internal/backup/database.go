package backup

import (
	"context"
	"errors"

	"github.com/Craterium/Craterium/internal/store"
)

// withDatabase reports whether the server's own database (pkg/serverdb) is
// on and, for a backup, whether its dump goes into the archive. A restore
// loads the dump whenever the database is on.
func (s *Service) withDatabase(ctx context.Context, serverID string, backup bool) bool {
	d, err := s.st.ServerDatabase(ctx, serverID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Warn("database settings", "server", serverID, "err", err)
		}
		return false
	}
	return d.Enabled && (!backup || d.Backup)
}
