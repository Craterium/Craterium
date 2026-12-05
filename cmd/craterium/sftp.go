package main

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/httpapi"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/sftpserver"
	"github.com/Craterium/Craterium/internal/store"
)

// startSFTP runs the panel's SFTP server ([sftp] in the config) for servers
// on every node.
func startSFTP(ctx context.Context, cfg config.Config, st *store.Store, srv *httpapi.Server, log *slog.Logger) error {
	if !cfg.SFTP.Enabled {
		srv.SetSFTP(nil)
		return nil
	}
	reg := srv.Nodes()
	svc, err := sftpserver.New(st, func(id string) nodes.Runtime { return reg.For(id) }, cfg.Data.Dir, log.With("component", "sftp"))
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", cfg.SFTP.Addr)
	if err != nil {
		return fmt.Errorf("sftp: %w (set sftp.addr, or sftp.enabled = false)", err)
	}
	svc.Quota = srv.Quota()
	srv.SetSFTP(svc)
	log.Info("sftp listening", "addr", ln.Addr().String(), "host_key", svc.Fingerprint())
	go func() {
		if err := svc.Serve(ctx, ln); err != nil {
			log.Error("sftp server stopped", "err", err)
		}
	}()
	return nil
}
