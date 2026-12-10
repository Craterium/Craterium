package panelsrc

import (
	"context"
	"log/slog"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
)

// Sessions writes the play sessions the proxy reports (gameproxy.Proxy.
// OnSession) to the store, in the background, for the player profile.
type Sessions struct {
	st    *store.Store
	log   *slog.Logger
	queue chan store.PlayerSession
}

// NewSessions writes reported sessions until ctx ends.
func NewSessions(ctx context.Context, st *store.Store, log *slog.Logger) *Sessions {
	s := &Sessions{st: st, log: log, queue: make(chan store.PlayerSession, 512)}
	go s.writer(ctx)
	return s
}

// Ended implements gameproxy.Proxy.OnSession. It never blocks: when the
// database is far behind, the session is dropped.
func (s *Sessions) Ended(serverID string, who gameproxy.LoginStart, start, end time.Time) {
	if who.Name == "" {
		return
	}
	select {
	case s.queue <- store.PlayerSession{ServerID: serverID, Name: who.Name, UUID: who.UUID, Bedrock: who.Bedrock, Start: start, End: end}:
	default:
		s.log.Debug("proxy: dropped a play session, the database is behind", "server", serverID)
	}
}

func (s *Sessions) writer(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case p := <-s.queue:
			wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			if err := s.st.AddPlayerSession(wctx, p); err != nil && ctx.Err() == nil {
				// a deleted server (foreign key) or a busy database
				s.log.Debug("proxy: recording a play session failed", "server", p.ServerID, "err", err)
			}
			cancel()
		}
	}
}
