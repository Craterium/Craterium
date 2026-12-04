package nodes

import (
	"context"
	"io"

	"github.com/Craterium/Craterium/pkg/sftpd"
)

// SFTP is implemented by runtimes that can serve an SFTP session in a
// server's folder (the local node always; remote nodes through the agent).
// The panel does SSH and the login; rwc carries the subsystem's bytes.
type SFTP interface {
	// ServeSFTP blocks until the session ends. o.CanWrite is only used on the
	// local node; an agent checks its own runtime.
	ServeSFTP(ctx context.Context, serverID string, rwc io.ReadWriteCloser, o sftpd.Options) error
}

func (l Local) ServeSFTP(ctx context.Context, id string, rwc io.ReadWriteCloser, o sftpd.Options) error {
	root, err := l.root(id)
	if err != nil {
		return err
	}
	defer root.Close()
	stop := context.AfterFunc(ctx, func() { rwc.Close() })
	defer stop()
	return sftpd.Serve(rwc, root, o)
}
