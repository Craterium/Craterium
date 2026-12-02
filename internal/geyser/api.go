package geyser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// DownloadHost is GeyserMC's download API. Geyser and Floodgate come from
// there; every file is checked against the sha256 the API publishes.
const DownloadHost = "download.geysermc.org"

// Build is one build of a GeyserMC project, as the download API lists it.
type Build struct {
	Project   string              `json:"project_id"`
	Version   string              `json:"version"`
	Build     int                 `json:"build"`
	Time      time.Time           `json:"time"`
	Downloads map[string]Download `json:"downloads"`
}

// Download is one file of a build (per platform: standalone, spigot, ...).
type Download struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

// Label is how the panel shows a build: "2.12.1 (build 1317)".
func (b Build) Label() string {
	if b.Version == "" {
		return ""
	}
	return fmt.Sprintf("%s (build %d)", b.Version, b.Build)
}

var (
	versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+-]{0,40}$`)
	sha256Re  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	jarRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,80}\.jar$`)
)

// Client talks to the download API.
type Client struct {
	Base string // https://download.geysermc.org (tests: a local server)
	HTTP *http.Client
	UA   string
}

// NewClient returns a client for the public API.
func NewClient(userAgent string) *Client {
	return &Client{Base: "https://" + DownloadHost, HTTP: &http.Client{Timeout: 5 * time.Minute}, UA: userAgent}
}

// Latest returns the newest build of project (geyser, floodgate).
func (c *Client) Latest(ctx context.Context, project string) (Build, error) {
	var b Build
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/v2/projects/"+url.PathEscape(project)+"/versions/latest/builds/latest", nil)
	if err != nil {
		return b, err
	}
	req.Header.Set("User-Agent", c.UA)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return b, fmt.Errorf("GeyserMC download API: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return b, fmt.Errorf("GeyserMC download API: %s", res.Status)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&b); err != nil {
		return b, fmt.Errorf("GeyserMC download API: %w", err)
	}
	if b.Project != project || !versionRe.MatchString(b.Version) || b.Build <= 0 {
		return b, errors.New("GeyserMC download API: unexpected answer")
	}
	for k, d := range b.Downloads {
		d.SHA256 = strings.ToLower(d.SHA256)
		if !sha256Re.MatchString(d.SHA256) || !jarRe.MatchString(d.Name) {
			delete(b.Downloads, k) // never offer a file without a usable hash
			continue
		}
		b.Downloads[k] = d
	}
	return b, nil
}

// URL is where a build's file for platform is downloaded from.
func (c *Client) URL(b Build, platform string) string {
	return fmt.Sprintf("%s/v2/projects/%s/versions/%s/builds/%d/downloads/%s",
		c.Base, url.PathEscape(b.Project), url.PathEscape(b.Version), b.Build, url.PathEscape(platform))
}

// FileURL is like URL for the public host, for nodes that download
// themselves (pkg/fileops only allows download.geysermc.org).
func FileURL(b Build, platform string) string {
	return fmt.Sprintf("https://%s/v2/projects/%s/versions/%s/builds/%d/downloads/%s",
		DownloadHost, url.PathEscape(b.Project), url.PathEscape(b.Version), b.Build, url.PathEscape(platform))
}

// maxJar bounds a downloaded jar (Geyser standalone is about 60 MB).
const maxJar = 256 << 20

// Fetch downloads a build's file for platform to dst (through dst+".part",
// renamed once the sha256 matches). Nothing is left behind on failure.
func (c *Client) Fetch(ctx context.Context, b Build, platform, dst string) error {
	d, ok := b.Downloads[platform]
	if !ok {
		return fmt.Errorf("%s %s has no %s download", b.Project, b.Version, platform)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL(b, platform), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", c.UA)
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", d.Name, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: %s", d.Name, res.Status)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		return err
	}
	part := dst + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(res.Body, maxJar+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		err = fmt.Errorf("downloading %s: %w", d.Name, err)
	case n > maxJar:
		err = fmt.Errorf("%s is larger than %d MB", d.Name, maxJar>>20)
	case hex.EncodeToString(h.Sum(nil)) != d.SHA256:
		err = fmt.Errorf("%s does not match the sha256 GeyserMC published; nothing was changed", d.Name)
	}
	if err != nil {
		_ = os.Remove(part)
		return err
	}
	return os.Rename(part, dst)
}
