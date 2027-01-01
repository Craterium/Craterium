// Package dockerapi is a small client for the Docker Engine API over its Unix
// socket: just what the server runtime needs (images, containers, attach, logs).
// It talks HTTP directly instead of pulling in the Docker SDK.
package dockerapi

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/progress"
)

// ErrNotFound is returned for missing images and containers.
var ErrNotFound = errors.New("not found")

type Client struct {
	socket string
	hc     *http.Client
}

// SocketPath returns the socket from DOCKER_HOST (unix:// only) or the default.
func SocketPath(configured string) string {
	if configured != "" {
		return strings.TrimPrefix(configured, "unix://")
	}
	if h := os.Getenv("DOCKER_HOST"); strings.HasPrefix(h, "unix://") {
		return strings.TrimPrefix(h, "unix://")
	}
	return "/var/run/docker.sock"
}

func New(socket string) *Client {
	dial := func(ctx context.Context, _, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socket)
	}
	return &Client{socket: socket, hc: &http.Client{Transport: &http.Transport{DialContext: dial, MaxIdleConns: 4}}}
}

// Error is an error answer from the daemon.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return fmt.Sprintf("docker: %s (%d)", e.Message, e.Status) }

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	res, err := c.request(ctx, method, path, q, body)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, res.Body)
	return nil
}

func (c *Client) request(ctx context.Context, method, path string, q url.Values, body any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = strings.NewReader(string(b))
	}
	u := "http://docker" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode >= 300 && res.StatusCode != http.StatusNotModified {
		defer res.Body.Close()
		var e struct{ Message string }
		_ = json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)
		if res.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("%w: %s", ErrNotFound, e.Message)
		}
		return nil, &Error{Status: res.StatusCode, Message: e.Message}
	}
	return res, nil
}

// Version describes the daemon.
type Version struct {
	Version    string
	APIVersion string `json:"ApiVersion"`
	Os, Arch   string
}

func (c *Client) Version(ctx context.Context) (Version, error) {
	var v Version
	err := c.do(ctx, http.MethodGet, "/version", nil, nil, &v)
	return v, err
}

// ImageExists reports whether the image is present locally.
func (c *Client) ImageExists(ctx context.Context, ref string) (bool, error) {
	err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// Pull downloads an image. status gets one line per status change; the bytes
// of all layers go to the context's progress reporter (pkg/progress), if any.
func (c *Client) Pull(ctx context.Context, ref string, status func(string)) error {
	q := url.Values{"fromImage": {ref}}
	if !strings.Contains(ref, "@") { // a digest reference pulls as it is
		name, tag := ref, "latest"
		if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
			name, tag = ref[:i], ref[i+1:]
		}
		q = url.Values{"fromImage": {name}, "tag": {tag}}
	}
	res, err := c.request(ctx, http.MethodPost, "/images/create", q, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	dec := json.NewDecoder(res.Body)
	last := ""
	// per-layer bytes add up to one report for the context's reporter, if any
	var layers *progress.Layers
	if fn := progress.From(ctx); fn != nil {
		layers = progress.NewLayers(progress.New(fn, "Downloading the image", progress.Bytes, 0))
	}
	for {
		var m struct {
			Status, Error, ID string
			ErrorDetail       struct{ Message string }
			ProgressDetail    struct{ Current, Total int64 }
		}
		if err := dec.Decode(&m); err == io.EOF {
			layers.Finish()
			return nil
		} else if err != nil {
			return err
		}
		if m.Error != "" {
			return errors.New(m.Error)
		}
		if m.ID != "" {
			layers.Update(m.ID, m.Status, m.ProgressDetail.Current, m.ProgressDetail.Total)
		}
		// per-layer progress is noise; report the overall steps ("Pulling from",
		// "Digest", "Downloaded newer image")
		if status != nil && m.ID == "" && m.Status != "" && m.Status != last {
			status(m.Status)
			last = m.Status
		}
	}
}

// ---- containers ----

type ContainerConfig struct {
	Image        string
	Cmd          []string            `json:",omitempty"`
	Entrypoint   []string            `json:",omitempty"`
	Env          []string            `json:",omitempty"`
	User         string              `json:",omitempty"`
	WorkingDir   string              `json:",omitempty"`
	Labels       map[string]string   `json:",omitempty"`
	ExposedPorts map[string]struct{} `json:",omitempty"`
	OpenStdin    bool
	StdinOnce    bool
	AttachStdin  bool
	AttachStdout bool
	AttachStderr bool
	Tty          bool
	StopSignal   string       `json:",omitempty"`
	Healthcheck  *Healthcheck `json:",omitempty"`
	HostConfig   HostConfig
	// NetworkingConfig attaches the container to its first network with
	// aliases (see EndpointSettings); more networks are joined after create.
	NetworkingConfig *NetworkingConfig `json:",omitempty"`
}

type HostConfig struct {
	Binds          []string                 `json:",omitempty"`
	PortBindings   map[string][]PortBinding `json:",omitempty"`
	Memory         int64                    `json:",omitempty"`
	MemorySwap     int64                    `json:",omitempty"`
	NanoCPUs       int64                    `json:"NanoCpus,omitempty"`
	PidsLimit      int64                    `json:",omitempty"`
	OomScoreAdj    int                      `json:",omitempty"`
	ReadonlyRootfs bool                     `json:",omitempty"`
	Tmpfs          map[string]string        `json:",omitempty"`
	CapDrop        []string                 `json:",omitempty"`
	CapAdd         []string                 `json:",omitempty"`
	SecurityOpt    []string                 `json:",omitempty"`
	Init           *bool                    `json:",omitempty"`
	LogConfig      *LogConfig               `json:",omitempty"`
	RestartPolicy  *RestartPolicy           `json:",omitempty"`
	AutoRemove     bool                     `json:",omitempty"`
	// NetworkMode is "bridge" (the default), "host", "none", "container:<id>"
	// or the name of a network to join.
	NetworkMode string `json:",omitempty"`
}

type PortBinding struct {
	HostIP   string `json:"HostIp"`
	HostPort string
}

type LogConfig struct {
	Type   string
	Config map[string]string `json:",omitempty"`
}

type RestartPolicy struct{ Name string }

// Create creates a container and returns its id.
func (c *Client) Create(ctx context.Context, name string, cfg ContainerConfig) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", q, cfg, &out)
	return out.ID, err
}

func (c *Client) Start(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil)
}

// Kill sends SIGKILL.
func (c *Client) Kill(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+id+"/kill", nil, nil, nil)
}

// Remove deletes a container (force: even if it is running).
func (c *Client) Remove(ctx context.Context, id string, force bool) error {
	q := url.Values{}
	if force {
		q.Set("force", "1")
	}
	err := c.do(ctx, http.MethodDelete, "/containers/"+id, q, nil, nil)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

// Wait blocks until the container stops and returns its exit code.
func (c *Client) Wait(ctx context.Context, id string) (int, error) {
	var out struct {
		StatusCode int
		Error      *struct{ Message string }
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+id+"/wait", url.Values{"condition": {"not-running"}}, nil, &out); err != nil {
		return -1, err
	}
	if out.Error != nil && out.Error.Message != "" {
		return out.StatusCode, errors.New(out.Error.Message)
	}
	return out.StatusCode, nil
}

type Container struct {
	ID    string `json:"Id"`
	Name  string
	Image string
	State struct {
		Status     string
		Running    bool
		Pid        int // the container's init process on the host, 0 when stopped
		ExitCode   int
		StartedAt  time.Time
		FinishedAt time.Time
		OOMKilled  bool
		Health     *struct{ Status string } `json:",omitempty"` // starting, healthy, unhealthy
	}
	Config struct {
		Image  string
		Labels map[string]string
	}
	HostConfig struct {
		NetworkMode string
	}
	Mounts          []Mount
	NetworkSettings struct {
		Networks map[string]Endpoint
		Ports    map[string][]PortBinding // published ports, "3306/tcp" → host bindings
	}
}

// Mount is a volume or bind mount of a container. Source is the path on the
// Docker host (for volumes, the volume's folder there).
type Mount struct {
	Type        string
	Name        string
	Source      string
	Destination string
	RW          bool
}

// Endpoint is a container's attachment to a network.
type Endpoint struct {
	NetworkID string
	IPAddress string
	Aliases   []string
}

func (c *Client) Inspect(ctx context.Context, id string) (Container, error) {
	var out Container
	err := c.do(ctx, http.MethodGet, "/containers/"+id+"/json", nil, nil, &out)
	return out, err
}

// ---- networks ----

// NetworkInfo describes a network.
type NetworkInfo struct {
	ID      string `json:"Id"`
	Name    string
	Driver  string
	Options map[string]string
	Labels  map[string]string
}

// Network inspects a network by name or id; ErrNotFound when there is none.
func (c *Client) Network(ctx context.Context, name string) (NetworkInfo, error) {
	var out NetworkInfo
	err := c.do(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, nil, &out)
	return out, err
}

// CreateNetwork creates a bridge network with driver options. A network that
// already exists is not an error (two panels racing, or a restart).
func (c *Client) CreateNetwork(ctx context.Context, name string, labels, options map[string]string) error {
	body := map[string]any{"Name": name, "Driver": "bridge", "Labels": labels, "Options": options}
	err := c.do(ctx, http.MethodPost, "/networks/create", nil, body, nil)
	var de *Error
	if errors.As(err, &de) && de.Status == http.StatusConflict {
		return nil
	}
	return err
}

// ConnectNetwork attaches a container to a network.
func (c *Client) ConnectNetwork(ctx context.Context, network, container string) error {
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, map[string]string{"Container": container}, nil)
}

// Logs returns the container's output since the given time (zero: all of it),
// stdout and stderr merged in order.
func (c *Client) Logs(ctx context.Context, id string, since time.Time, w io.Writer) error {
	q := url.Values{"stdout": {"1"}, "stderr": {"1"}}
	if !since.IsZero() {
		q.Set("since", fmt.Sprintf("%d.%09d", since.Unix(), since.Nanosecond()))
	}
	res, err := c.request(ctx, http.MethodGet, "/containers/"+id+"/logs", q, nil)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return Demux(res.Body, w)
}

// Attach connects to the container's stdin, stdout and stderr. Output is
// demultiplexed into one stream; write commands to the returned conn.
type Attachment struct {
	conn net.Conn
	br   *bufio.Reader
}

func (a *Attachment) Write(p []byte) (int, error) { return a.conn.Write(p) }
func (a *Attachment) Close() error                { return a.conn.Close() }

// CopyOutput copies the container's output to w until the stream ends.
func (a *Attachment) CopyOutput(w io.Writer) error { return Demux(a.br, w) }

func (c *Client) Attach(ctx context.Context, id string) (*Attachment, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, err
	}
	path := "/containers/" + id + "/attach?stream=1&stdin=1&stdout=1&stderr=1"
	req := "POST " + path + " HTTP/1.1\r\nHost: docker\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: 0\r\n\r\n"
	if _, err := io.WriteString(conn, req); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, nil)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if res.StatusCode != http.StatusSwitchingProtocols && res.StatusCode != http.StatusOK {
		conn.Close()
		if res.StatusCode == http.StatusNotFound {
			return nil, ErrNotFound
		}
		return nil, &Error{Status: res.StatusCode, Message: "attach failed"}
	}
	return &Attachment{conn: conn, br: br}, nil
}

// Demux turns Docker's multiplexed stream (8-byte headers: stream, 0, 0, 0,
// big-endian size) into plain output. Used when the container has no TTY.
func Demux(r io.Reader, w io.Writer) error {
	var hdr [8]byte
	for {
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			if err == io.EOF || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		if _, err := io.CopyN(w, r, n); err != nil {
			return err
		}
	}
}

// InspectRaw returns the container's inspect document as Docker sent it (for
// recreating a container with every setting it has).
func (c *Client) InspectRaw(ctx context.Context, id string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &out)
	return out, err
}

// CreateRaw creates a container from a raw create body.
func (c *Client) CreateRaw(ctx context.Context, name string, body json.RawMessage) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	q := url.Values{}
	if name != "" {
		q.Set("name", name)
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", q, body, &out)
	return out.ID, err
}

// Rename gives a container a new name.
func (c *Client) Rename(ctx context.Context, id, name string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/rename", url.Values{"name": {name}}, nil, nil)
}

// Stop asks the container to stop (its stop signal), killing it after timeout.
func (c *Client) Stop(ctx context.Context, id string, timeout time.Duration) error {
	err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop", url.Values{"t": {fmt.Sprint(int(timeout.Seconds()))}}, nil, nil)
	var de *Error
	if errors.As(err, &de) && de.Status == http.StatusNotModified {
		return nil // already stopped
	}
	return err
}

// ImageInspectRaw returns an image's inspect document.
func (c *Client) ImageInspectRaw(ctx context.Context, ref string) (json.RawMessage, error) {
	var out json.RawMessage
	err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, &out)
	return out, err
}

// ---- stats ----

// Stats is one resource reading of a container (the parts the panel uses).
type Stats struct {
	Read     time.Time `json:"read"`
	CPUStats struct {
		CPUUsage struct {
			TotalUsage uint64 `json:"total_usage"` // CPU time in nanoseconds, all cores
		} `json:"cpu_usage"`
	} `json:"cpu_stats"`
	MemoryStats struct {
		Usage uint64            `json:"usage"`
		Limit uint64            `json:"limit"`
		Stats map[string]uint64 `json:"stats"`
	} `json:"memory_stats"`
}

// MemUsed is the memory the container uses without the page cache it could
// drop: the number `docker stats` shows.
func (s Stats) MemUsed() uint64 {
	u := s.MemoryStats.Usage
	cache, ok := s.MemoryStats.Stats["inactive_file"] // cgroup v2
	if !ok {
		cache = s.MemoryStats.Stats["total_inactive_file"] // cgroup v1
	}
	if cache < u {
		return u - cache
	}
	return u
}

// Stats takes one reading of a running container without waiting for a
// second one (one-shot), so it answers at once. CPU percentages need two
// readings; the caller keeps the previous one.
func (c *Client) Stats(ctx context.Context, id string) (Stats, error) {
	var out Stats
	err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/stats", url.Values{"stream": {"false"}, "one-shot": {"true"}}, nil, &out)
	return out, err
}

// ContainerSummary is one entry of a container list.
type ContainerSummary struct {
	ID     string `json:"Id"`
	Names  []string
	State  string // created, running, exited, ...
	Labels map[string]string
	Ports  []struct {
		PrivatePort int
		PublicPort  int    // 0: not published
		Type        string // tcp, udp
	}
	HostConfig struct {
		NetworkMode string
	}
}

// Name is the container's name without Docker's leading slash.
func (c ContainerSummary) Name() string {
	if len(c.Names) == 0 {
		return c.ID[:min(12, len(c.ID))]
	}
	return strings.TrimPrefix(c.Names[0], "/")
}

// ListRunning lists every running container.
func (c *Client) ListRunning(ctx context.Context) ([]ContainerSummary, error) {
	var out []ContainerSummary
	err := c.do(ctx, http.MethodGet, "/containers/json", nil, nil, &out)
	return out, err
}

// ListByLabel lists every container (running or not) that has label, given
// as "key" or "key=value".
func (c *Client) ListByLabel(ctx context.Context, label string) ([]ContainerSummary, error) {
	f, _ := json.Marshal(map[string][]string{"label": {label}})
	var out []ContainerSummary
	err := c.do(ctx, http.MethodGet, "/containers/json", url.Values{"all": {"1"}, "filters": {string(f)}}, nil, &out)
	return out, err
}
