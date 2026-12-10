package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

// setUserPassword is `craterium -set-password <username>`: the way back in
// for an admin who signs in only through an identity server (OIDC, LDAP) when
// that server is down or misconfigured, and no other admin can help. The new
// password is read from standard input (one line), never from the command
// line, so it does not end up in the shell history or the process list.
func setUserPassword(ctx context.Context, st *store.Store, username string, in io.Reader) error {
	u, err := st.UserByUsername(ctx, username)
	if err != nil {
		return fmt.Errorf("user %q: %w", username, err)
	}
	fmt.Printf("New password for %s (one line, then Enter): ", u.Username)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		return fmt.Errorf("read the password: %w", err)
	}
	pw := strings.TrimRight(line, "\r\n")
	fmt.Println()
	if err := auth.CheckPasswordPolicy(pw); err != nil {
		return err
	}
	hash, err := auth.HashPassword(pw)
	if err != nil {
		return err
	}
	if err := st.UpdatePassword(ctx, u.ID, hash); err != nil {
		return err
	}
	_ = st.DeleteAllUserSessions(ctx, u.ID)
	st.Audit(ctx, "", "password.changed", u.ID, u.Username+" (command line)")
	fmt.Printf("Set a new password for %s and signed them out everywhere. Admins can always sign in with a password.\n", u.Username)
	return nil
}
