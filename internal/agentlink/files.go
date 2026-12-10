package agentlink

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
)

// fileErr turns the agent's answer into the error the local runtime would give.
func fileErr(err error) error {
	var re *protocol.RemoteError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, protocol.ErrClosed):
		return &fileops.Error{Code: fileops.CodeConflict, Message: "The node is offline: its agent is not connected."}
	case errors.As(err, &re):
		code := re.Code
		if code == "" {
			code = fileops.CodeUnprocessable
		}
		return &fileops.Error{Code: code, Message: re.Message}
	}
	return err
}

func (r *Remote) FileOp(ctx context.Context, serverID, op string, params, out any) error {
	p, err := r.peerOrErr()
	if err != nil {
		return fileErr(protocol.ErrClosed)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	timeout := callTimeout * 4 // extract and compress can take a while
	if op == fileops.OpAddonFetch || op == fileops.OpAddonScan || op == fileops.OpWorldScan {
		timeout = fileops.AddonFetchTimeout + callTimeout // a download, hashing many jars, or measuring worlds
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	call := nodeapi.FilesOp{Server: serverID, Op: op, Params: raw}
	if fn := progress.From(ctx); fn != nil && op == fileops.OpAddonFetch {
		// several installs on one server can run at once: each gets an id
		call.ProgressID, _ = auth.NewToken("")
		defer r.watchProgress(serverID, nodeapi.CallFiles, call.ProgressID, fn)()
	}
	return fileErr(p.Call(cctx, nodeapi.CallFiles, call, out))
}

// stream opens a stream of the given kind. The call's reply arrives when the
// agent is done with the stream; it is sent on the returned channel. Errors
// are as the agent sent them (protocol.ErrClosed, *protocol.RemoteError); the
// caller maps them.
func (r *Remote) stream(ctx context.Context, open nodeapi.StreamOpen, out any) (net.Conn, <-chan error, error) {
	p, err := r.peerOrErr()
	if err != nil {
		return nil, nil, protocol.ErrClosed
	}
	open.Token, _ = auth.NewToken("crst_")
	ch := r.hub.expectStream(open.Token, r.nodeID)
	reply := make(chan error, 1)
	go func() { reply <- p.Call(ctx, nodeapi.CallStream, open, out) }()
	select {
	case c := <-ch:
		return c, reply, nil
	case err := <-reply:
		r.hub.forgetStream(open.Token)
		if err == nil {
			err = errors.New("the node answered without opening the stream")
		}
		return nil, nil, err
	case <-ctx.Done():
		r.hub.forgetStream(open.Token)
		return nil, nil, ctx.Err()
	}
}

func (r *Remote) Upload(ctx context.Context, serverID, path string, body io.Reader) (int64, error) {
	var res nodeapi.UploadResult
	c, reply, err := r.stream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamUpload, Server: serverID, Path: path}, &res)
	if err != nil {
		return 0, fileErr(err)
	}
	_, cerr := io.Copy(c, body)
	c.Close()
	if err := <-reply; err != nil {
		return 0, fileErr(err)
	}
	if cerr != nil {
		return 0, cerr
	}
	return res.Size, nil
}

func (r *Remote) Download(ctx context.Context, serverID string, paths []string, w io.Writer) error {
	c, reply, err := r.stream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamDownload, Server: serverID, Paths: paths}, nil)
	if err != nil {
		return fileErr(err)
	}
	_, cerr := io.Copy(w, c)
	c.Close()
	if err := <-reply; err != nil {
		return fileErr(err)
	}
	return cerr
}
