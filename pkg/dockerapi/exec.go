package dockerapi

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Healthcheck is a container's health check (durations in nanoseconds, as
// the Engine API takes them).
type Healthcheck struct {
	Test        []string
	Interval    time.Duration `json:",omitempty"`
	Timeout     time.Duration `json:",omitempty"`
	StartPeriod time.Duration `json:",omitempty"`
	Retries     int           `json:",omitempty"`
}

// NetworkingConfig sets the endpoint of the network a container is created on.
type NetworkingConfig struct {
	EndpointsConfig map[string]EndpointSettings
}

// EndpointSettings are a container's settings on one network.
type EndpointSettings struct {
	Aliases []string `json:",omitempty"`
}

// NetworkCreate describes a new bridge network. Internal networks have no
// route out of the host: containers on them reach each other, nothing else.
type NetworkCreate struct {
	Name     string
	Internal bool
	Labels   map[string]string
	Options  map[string]string
}

// CreateNetworkWith creates a bridge network. A network that already exists
// is not an error.
func (c *Client) CreateNetworkWith(ctx context.Context, n NetworkCreate) error {
	body := map[string]any{"Name": n.Name, "Driver": "bridge", "Internal": n.Internal, "Labels": n.Labels, "Options": n.Options}
	err := c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	var de *Error
	if errors.As(err, &de) && de.Status == http.StatusConflict {
		return nil
	}
	return err
}

// RemoveNetwork deletes a network; a missing one is not an error.
func (c *Client) RemoveNetwork(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(name), nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// ConnectNetworkAliases attaches a container to a network under extra DNS
// names. Joining a network the container is already on is not an error.
func (c *Client) ConnectNetworkAliases(ctx context.Context, network, container string, aliases []string) error {
	body := map[string]any{"Container": container, "EndpointConfig": EndpointSettings{Aliases: aliases}}
	err := c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, body, nil)
	var de *Error
	if errors.As(err, &de) && de.Status == http.StatusForbidden && strings.Contains(de.Message, "already exists") {
		return nil
	}
	return err
}

// LogsTail returns the last n lines of a container's output (stdout and
// stderr merged).
func (c *Client) LogsTail(ctx context.Context, id string, n int, w io.Writer) error {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}, "tail": {fmt.Sprint(n)}}
	res, err := c.request(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/logs", q, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return Demux(res.Body, w)
}

// ImageDigest returns the registry digest an image was pulled with
// ("name@sha256:..."), or its local id when it has none.
func (c *Client) ImageDigest(ctx context.Context, ref string) (string, error) {
	var out struct {
		ID          string `json:"Id"`
		RepoDigests []string
	}
	if err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, &out); err != nil {
		return "", err
	}
	if len(out.RepoDigests) > 0 {
		return out.RepoDigests[0], nil
	}
	return out.ID, nil
}

// ExecConfig is a command run in a running container.
type ExecConfig struct {
	Cmd  []string
	Env  []string `json:",omitempty"`
	User string   `json:",omitempty"`
}

// Exec runs a command in a running container and waits for it. stdin (may be
// nil) is copied to the command and closed at its end; stdout and stderr get
// its output. It returns the exit code.
func (c *Client) Exec(ctx context.Context, id string, cfg ExecConfig, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	create := map[string]any{
		"Cmd": cfg.Cmd, "Env": cfg.Env, "User": cfg.User,
		"AttachStdin": stdin != nil, "AttachStdout": true, "AttachStderr": true, "Tty": false,
	}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, create, &out); err != nil {
		return -1, err
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return -1, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	body := `{"Detach":false,"Tty":false}`
	req := "POST /exec/" + out.ID + "/start HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n" +
		"Content-Type: application/json\r\nContent-Length: " + fmt.Sprint(len(body)) + "\r\n\r\n" + body
	if _, err := io.WriteString(conn, req); err != nil {
		return -1, err
	}
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		return -1, err
	}
	if res.StatusCode != http.StatusSwitchingProtocols && res.StatusCode != http.StatusOK {
		return -1, &Error{Status: res.StatusCode, Message: "exec start failed"}
	}

	inErr := make(chan error, 1)
	if stdin != nil {
		go func() {
			_, err := io.Copy(conn, stdin)
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
			inErr <- err
		}()
	} else {
		inErr <- nil
	}
	if err := demux2(br, stdout, stderr); err != nil && ctx.Err() == nil {
		return -1, err
	}
	if ctx.Err() != nil {
		return -1, ctx.Err()
	}
	if err := <-inErr; err != nil && !errors.Is(err, net.ErrClosed) {
		return -1, fmt.Errorf("sending input: %w", err)
	}

	var info struct {
		Running  bool
		ExitCode int
	}
	for range 50 { // the exit code can lag the end of the stream a little
		if err := c.do(ctx, http.MethodGet, "/exec/"+out.ID+"/json", nil, nil, &info); err != nil {
			return -1, err
		}
		if !info.Running {
			return info.ExitCode, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return -1, errors.New("exec did not finish")
}

// demux2 splits Docker's multiplexed stream into stdout and stderr.
func demux2(r io.Reader, stdout, stderr io.Writer) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		w := stdout
		if hdr[0] == 2 {
			w = stderr
		}
		if w == nil {
			w = io.Discard
		}
		if _, err := io.CopyN(w, r, int64(binary.BigEndian.Uint32(hdr[4:]))); err != nil {
			return err
		}
	}
}
