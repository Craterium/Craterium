package craterapi

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Build is the subset of GET /v1/software/{id}/versions/{v}/builds/{b} the panel uses.
type Build struct {
	Software string `json:"software"`
	Version  string `json:"version"`
	ID       string `json:"id"`
	JavaMin  int    `json:"java_minimum"`
	EULA     *struct {
		Required    bool   `json:"required"`
		URL         string `json:"url"`
		AcceptParam string `json:"accept_param"`
	} `json:"eula"`
	Install struct {
		Required bool     `json:"required"`
		Args     []string `json:"args"`
	} `json:"install"`
	DefaultArtifact string     `json:"default_artifact"`
	DownloadPage    string     `json:"download_page_url"`
	Artifacts       []Artifact `json:"artifacts"`
}

type Artifact struct {
	Name        string            `json:"name"`
	FileName    string            `json:"file_name"`
	Size        int64             `json:"size"`
	Checksums   map[string]string `json:"checksums"`
	DownloadURL string            `json:"download_url"`

	// AllowUnverified is set by the caller, never by the API: an admin
	// confirmed downloading this artifact although it has no sha256.
	AllowUnverified bool `json:"-"`
}

// ErrUnverified: the API publishes no sha256 for the file, so the download
// cannot be checked, and nobody confirmed downloading it anyway.
var ErrUnverified = errors.New("the Craterium API publishes no sha256 for this file, so the download cannot be verified; an admin must confirm installing it unverified")

// SHA256 returns the checksum the API publishes for the artifact, or "".
func (a *Artifact) SHA256() string { return strings.TrimSpace(a.Checksums["sha256"]) }

// Artifact returns the default artifact, or the first one.
func (b *Build) Artifact() (*Artifact, error) {
	for i := range b.Artifacts {
		if b.Artifacts[i].Name == b.DefaultArtifact {
			return &b.Artifacts[i], nil
		}
	}
	if len(b.Artifacts) > 0 {
		return &b.Artifacts[0], nil
	}
	if b.DownloadPage != "" {
		return nil, fmt.Errorf("%s cannot be downloaded automatically; get it from %s and upload it", b.Software, b.DownloadPage)
	}
	return nil, errors.New("this build has no downloadable file")
}

func (c *Client) Build(ctx context.Context, baseURL, software, version, build string) (*Build, error) {
	var b Build
	u := fmt.Sprintf("%s/v1/software/%s/versions/%s/builds/%s", baseURL, url.PathEscape(software), url.PathEscape(version), url.PathEscape(build))
	return &b, c.get(ctx, u, &b)
}

// JavaFor returns the Java major a Minecraft version needs.
func (c *Client) JavaFor(ctx context.Context, baseURL, mcVersion string) (int, error) {
	var j struct {
		JavaMajor int `json:"java_major"`
	}
	if err := c.get(ctx, baseURL+"/v1/java/"+url.PathEscape(mcVersion), &j); err != nil {
		return 0, err
	}
	return j.JavaMajor, nil
}

// Progress is called while downloading with bytes done and the total (0 if unknown).
type Progress func(done, total int64)

// Download fetches an artifact into the file name inside dir, following the proxy
// redirect, and verifies its sha256. Without a sha256 from the API it refuses
// (ErrUnverified) unless a.AllowUnverified is set. acceptEULA is
// passed on behalf of the user. dir is opened as an os.Root: it is a server
// folder, and a symlink a server left there must not redirect the download.
func (c *Client) Download(ctx context.Context, baseURL string, a *Artifact, acceptEULA bool, dir, name string, progress Progress) error {
	if a.SHA256() == "" && !a.AllowUnverified {
		return ErrUnverified
	}
	u := a.DownloadURL
	if strings.HasPrefix(u, "/") {
		u = baseURL + u
	}
	if acceptEULA {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + "accept_eula=true"
	}
	if err := secureURL(u); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.userAgent)
	dl := &http.Client{Timeout: 30 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return secureURL(r.URL.String())
	}}
	res, err := dl.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: %s", a.FileName, res.Status)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	tmp := name + ".part"
	_ = root.Remove(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	h := sha256.New()
	total := res.ContentLength
	if total <= 0 {
		total = a.Size
	}
	pr := &progressReader{r: res.Body, total: total, fn: progress}
	_, err = io.Copy(io.MultiWriter(f, h), pr)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		root.Remove(tmp)
		return err
	}
	if want := a.SHA256(); want != "" {
		if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, want) {
			root.Remove(tmp)
			return fmt.Errorf("checksum mismatch for %s: got sha256 %s, want %s", a.FileName, got, want)
		}
	}
	return root.Rename(tmp, name)
}

type progressReader struct {
	r           io.Reader
	done, total int64
	last        time.Time
	fn          Progress
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	p.done += int64(n)
	if p.fn != nil && (time.Since(p.last) > 500*time.Millisecond || err == io.EOF) {
		p.last = time.Now()
		p.fn(p.done, p.total)
	}
	return n, err
}

// Raw performs a GET on a read-only catalog path (e.g. "/v1/software/paper/versions")
// and returns the status and body, for the panel to pass through to the browser.
func (c *Client) Raw(ctx context.Context, baseURL, pathAndQuery string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+pathAndQuery, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	res, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	return res.StatusCode, b, err
}

// secureURL refuses plain-http downloads, except from this machine (a Craterium
// API run locally for development): server jars run with the server's rights.
func secureURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if h := u.Hostname(); h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("refusing to download over %s: %s", cmp.Or(u.Scheme, "no scheme"), u.Redacted())
}
