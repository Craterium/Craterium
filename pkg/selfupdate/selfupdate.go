package selfupdate

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	maxSmall   = 1 << 20   // release.json, signature, checksums, API pages
	maxArchive = 512 << 20 // one release archive
)

// Source is a project's releases on GitHub.
type Source struct {
	Repo    string // e.g. Craterium/Craterium
	Project string // archive and binary name: craterium, craterium-agent
	// API is the GitHub API base ("" = https://api.github.com); tests point it elsewhere.
	API  string
	Keys []string // nil = TrustedKeys
	HTTP *http.Client
}

// Release is an available version.
type Release struct {
	Version    string `json:"version"`
	Tag        string `json:"tag"`
	Prerelease bool   `json:"prerelease"`
	URL        string `json:"url"` // the release page (notes)
	Published  string `json:"published_at"`
	assets     map[string]string
}

func (s *Source) client() *http.Client {
	if s.HTTP != nil {
		return s.HTTP
	}
	return &http.Client{Timeout: 10 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return secureURL(r.URL)
	}}
}

// secureURL refuses plain http except on this machine (tests, a local mirror).
func secureURL(u *url.URL) error {
	if u.Scheme == "https" {
		return nil
	}
	if u.Scheme == "http" {
		if h := u.Hostname(); h == "localhost" || net.ParseIP(h).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("refusing to download over %s", u.Scheme)
}

func (s *Source) get(ctx context.Context, rawURL string, max int64, accept string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if err := secureURL(u); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", s.Project+"-updater")
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	res, err := s.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", u.Redacted(), res.Status)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%s is larger than expected", u.Redacted())
	}
	return b, nil
}

// Latest returns the newest release above current, or nil when current is
// the newest. Drafts are never offered; pre-releases only with pre.
func (s *Source) Latest(ctx context.Context, current string, pre bool) (*Release, error) {
	api := s.API
	if api == "" {
		api = "https://api.github.com"
	}
	b, err := s.get(ctx, strings.TrimRight(api, "/")+"/repos/"+s.Repo+"/releases?per_page=30", 4*maxSmall, "application/vnd.github+json")
	if err != nil {
		return nil, err
	}
	var list []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		HTMLURL    string `json:"html_url"`
		Published  string `json:"published_at"`
		Assets     []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("release list: %w", err)
	}
	var best *Release
	for _, r := range list {
		v := strings.TrimPrefix(r.Tag, "v")
		if r.Draft || (r.Prerelease && !pre) || !validVersion(v) {
			continue
		}
		if best != nil && Compare(v, best.Version) <= 0 {
			continue
		}
		rel := &Release{Version: v, Tag: r.Tag, Prerelease: r.Prerelease, URL: r.HTMLURL, Published: r.Published, assets: map[string]string{}}
		for _, a := range r.Assets {
			rel.assets[a.Name] = a.URL
		}
		best = rel
	}
	if best == nil || (validVersion(strings.TrimPrefix(current, "v")) && Compare(best.Version, strings.TrimPrefix(current, "v")) <= 0) {
		return nil, nil
	}
	return best, nil
}

// Verified is a release whose signature and checksums checked out.
type Verified struct {
	*Release
	Manifest  *Manifest
	checksums map[string]string // file name -> sha256
}

// Verify fetches release.json, its signature and checksums.txt and checks them.
func (s *Source) Verify(ctx context.Context, rel *Release) (*Verified, error) {
	asset := func(name string) ([]byte, error) {
		u, ok := rel.assets[name]
		if !ok {
			return nil, fmt.Errorf("the release %s has no %s (it was not made by the release workflow)", rel.Tag, name)
		}
		return s.get(ctx, u, maxSmall, "")
	}
	data, err := asset(ManifestAsset)
	if err != nil {
		return nil, err
	}
	sig, err := asset(SignatureAsset)
	if err != nil {
		return nil, err
	}
	keys := s.Keys
	if keys == nil {
		keys = TrustedKeys
	}
	m, err := VerifyManifest(data, sig, keys)
	if err != nil {
		return nil, err
	}
	if m.Project != s.Project || m.Version != rel.Version {
		return nil, fmt.Errorf("release.json is for %s %s, not %s %s", m.Project, m.Version, s.Project, rel.Version)
	}
	sums, err := asset(ChecksumsAsset)
	if err != nil {
		return nil, err
	}
	if h := sha256.Sum256(sums); hex.EncodeToString(h[:]) != m.ChecksumsSHA256 {
		return nil, errors.New("checksums.txt does not match the signed release.json")
	}
	v := &Verified{Release: rel, Manifest: m, checksums: map[string]string{}}
	sc := bufio.NewScanner(bytes.NewReader(sums))
	for sc.Scan() {
		if f := strings.Fields(sc.Text()); len(f) == 2 {
			v.checksums[strings.TrimPrefix(f[1], "*")] = f[0]
		}
	}
	return v, nil
}

// ArchiveName is the release archive for a platform.
func ArchiveName(project, version, goos, goarch string) string {
	ext := ".tar.gz"
	if goos == "windows" {
		ext = ".zip"
	}
	return fmt.Sprintf("%s_%s_%s_%s%s", project, version, goos, goarch, ext)
}

// FetchBinary downloads this platform's archive, checks it against the
// signed checksums and writes the binary to a new file in dir (the folder of
// the running binary, so the swap is a rename on the same file system).
func (s *Source) FetchBinary(ctx context.Context, v *Verified, dir string) (string, error) {
	name := ArchiveName(s.Project, v.Version, runtime.GOOS, runtime.GOARCH)
	want, ok := v.checksums[name]
	u, ok2 := v.assets[name]
	if !ok || !ok2 {
		return "", fmt.Errorf("the release %s has no build for %s/%s", v.Tag, runtime.GOOS, runtime.GOARCH)
	}
	archive, err := s.get(ctx, u, maxArchive, "")
	if err != nil {
		return "", err
	}
	if h := sha256.Sum256(archive); hex.EncodeToString(h[:]) != want {
		return "", fmt.Errorf("%s does not match checksums.txt", name)
	}
	bin := s.Project
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	content, err := extract(archive, strings.HasSuffix(name, ".zip"), bin)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, "."+s.Project+"-update-*")
	if err != nil {
		return "", fmt.Errorf("cannot write next to the running binary (%s): %w", dir, err)
	}
	if _, err := f.Write(content); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Chmod(0o755); err != nil && runtime.GOOS != "windows" {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// extract returns the top-level file bin from a tar.gz or zip archive.
func extract(archive []byte, isZip bool, bin string) ([]byte, error) {
	if isZip {
		zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
		if err != nil {
			return nil, err
		}
		for _, f := range zr.File {
			if f.Name == bin {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, maxArchive))
			}
		}
		return nil, fmt.Errorf("%s is not in the archive", bin)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s is not in the archive", bin)
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg && strings.TrimPrefix(h.Name, "./") == bin {
			return io.ReadAll(io.LimitReader(tr, maxArchive))
		}
	}
}

// Replace swaps the running binary exe for next (both in the same folder).
// The old binary is kept as exe+".old" until the next update.
func Replace(exe, next string) error {
	old := exe + ".old"
	_ = os.Remove(old)
	if runtime.GOOS == "windows" {
		// a running .exe cannot be overwritten, but it can be renamed
		if err := os.Rename(exe, old); err != nil {
			return err
		}
		if err := os.Rename(next, exe); err != nil {
			_ = os.Rename(old, exe)
			return err
		}
		return nil
	}
	if err := os.Link(exe, old); err != nil {
		// no hard links (some file systems): a copy will do
		if b, rerr := os.ReadFile(exe); rerr == nil {
			_ = os.WriteFile(old, b, 0o755)
		}
	}
	return os.Rename(next, exe)
}

// Executable is the running binary, with symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}

// CanReplace reports why the running binary cannot be replaced, or "".
func CanReplace(exe string) string {
	f, err := os.CreateTemp(filepath.Dir(exe), ".update-check-*")
	if err != nil {
		return "the panel cannot write to " + filepath.Dir(exe) + " (where its binary is)"
	}
	f.Close()
	os.Remove(f.Name())
	return ""
}

// ---- versions ----

func validVersion(v string) bool {
	_, ok := parse(v)
	return ok
}

type version struct {
	nums [3]int
	pre  []string
}

func parse(v string) (version, bool) {
	var out version
	v, _, _ = strings.Cut(v, "+") // build metadata does not count
	core, pre, hasPre := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return out, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return out, false
		}
		out.nums[i] = n
	}
	if hasPre {
		if pre == "" {
			return out, false
		}
		out.pre = strings.Split(pre, ".")
	}
	return out, true
}

// Compare orders semantic versions (without a leading v): -1, 0 or 1.
// Unparsable versions sort first.
func Compare(a, b string) int {
	va, oka := parse(a)
	vb, okb := parse(b)
	switch {
	case !oka && !okb:
		return strings.Compare(a, b)
	case !oka:
		return -1
	case !okb:
		return 1
	}
	for i := range 3 {
		if va.nums[i] != vb.nums[i] {
			if va.nums[i] < vb.nums[i] {
				return -1
			}
			return 1
		}
	}
	// a release is newer than its pre-releases
	switch {
	case len(va.pre) == 0 && len(vb.pre) == 0:
		return 0
	case len(va.pre) == 0:
		return 1
	case len(vb.pre) == 0:
		return -1
	}
	for i := 0; i < len(va.pre) && i < len(vb.pre); i++ {
		x, y := va.pre[i], vb.pre[i]
		nx, ex := strconv.Atoi(x)
		ny, ey := strconv.Atoi(y)
		switch {
		case ex == nil && ey == nil:
			if nx != ny {
				if nx < ny {
					return -1
				}
				return 1
			}
		case ex == nil:
			return -1
		case ey == nil:
			return 1
		default:
			if c := strings.Compare(x, y); c != 0 {
				return c
			}
		}
	}
	return cmp.Compare(len(va.pre), len(vb.pre))
}
