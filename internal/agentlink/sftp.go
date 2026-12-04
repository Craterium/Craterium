package agentlink

import (
	"context"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/sftpd"
)

// ErrNoSFTP: the node's agent is too old to serve SFTP (it does not announce
// nodeapi.FeatureSFTP).
var ErrNoSFTP = errors.New("this node's agent does not support SFTP yet; update the agent")

// ServeSFTP passes an SFTP session to the agent, which serves it in the
// server's folder with pkg/sftpd (stream kind nodeapi.StreamSFTP). The panel
// keeps SSH, the login and the limits; the bytes of the subsystem cross the
// node's connection like game traffic does.
func (r *Remote) ServeSFTP(ctx context.Context, id string, rwc io.ReadWriteCloser, o sftpd.Options) error {
	c, reply, err := r.stream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamSFTP, Server: id, Paths: o.NoRead}, nil)
	if err != nil {
		var re *protocol.RemoteError
		if errors.As(err, &re) && strings.Contains(re.Message, "unknown stream kind") {
			return ErrNoSFTP
		}
		return fileErr(err)
	}
	done := make(chan struct{}, 2)
	go func() { io.Copy(c, rwc); c.Close(); done <- struct{}{} }()
	go func() { io.Copy(rwc, c); rwc.Close(); done <- struct{}{} }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	c.Close()
	rwc.Close()
	// the agent answers once its side of the session ended
	select {
	case <-reply:
	case <-time.After(callTimeout):
	}
	return nil
}
