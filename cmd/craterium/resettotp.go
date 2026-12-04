package main

import (
	"context"
	"fmt"
	"time"

	"github.com/Craterium/Craterium/internal/httpapi"
	"github.com/Craterium/Craterium/internal/store"
)

// resetUserTOTP is `craterium -reset-totp <username>`: the way back in for
// an admin who lost their phone when no other admin can reset it in Users.
// Whoever runs it has the host (and the database) anyway.
func resetUserTOTP(ctx context.Context, st *store.Store, username string) error {
	u, err := st.UserByUsername(ctx, username)
	if err != nil {
		return fmt.Errorf("user %q: %w", username, err)
	}
	if !u.TOTPEnabled() {
		fmt.Printf("%s has no authenticator app set up.\n", u.Username)
		return nil
	}
	if err := st.ResetTOTP(ctx, u.ID, httpapi.TOTPResetNotice("Someone with access to the panel host", time.Now())); err != nil {
		return err
	}
	_ = st.DeleteAllUserSessions(ctx, u.ID)
	st.Audit(ctx, "", "user.totp_reset", u.ID, u.Username+" (command line)")
	fmt.Printf("Turned off the authenticator app of %s. They sign in with their password and can set it up again in Account.\n", u.Username)
	return nil
}
