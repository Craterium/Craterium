package fileops

// Plugins and mods: jars in plugins/ or mods/. The panel finds them on
// Modrinth or Hangar and tells the node what to download; the node fetches
// the file itself (https, known hosts only, size limit), checks the hash the
// panel got from the API and puts it in place without overwriting anything
// it was not asked to replace. Scanning hashes every jar so the panel can
// identify them.

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/progress"
)

// Operations on plugins/ and mods/.
const (
	OpAddonScan   = "addons.scan"
	OpAddonFetch  = "addons.fetch"
	OpAddonToggle = "addons.toggle"
	OpAddonRemove = "addons.remove"
)

const (
	// MaxAddonSize bounds one downloaded or scanned jar.
	MaxAddonSize = 256 << 20
	// MaxAddonFiles bounds how many jars a scan hashes.
	MaxAddonFiles = 1000
	// AddonFetchTimeout bounds one download.
	AddonFetchTimeout = 4 * time.Minute
	disabledSuffix    = ".disabled"
)

// AddonDirs are the folders the addon operations work in.
var AddonDirs = []string{"plugins", "mods"}

// AddonHosts are the only hosts the node downloads plugins and mods from,
// also after redirects. Tests may change it.
var AddonHosts = []string{"cdn.modrinth.com", "cdn-raw.modrinth.com", "hangarcdn.papermc.io", "hangar.papermc.io",
	// Floodgate for Bedrock players (GeyserMC's download API, with sha256)
	"download.geysermc.org"}

// AddonClient downloads plugins and mods. Tests may replace it; its
// CheckRedirect is replaced by the host check.
var AddonClient = &http.Client{Timeout: AddonFetchTimeout}

// UserAgent is sent with downloads; the panel and the agent set their version.
var UserAgent = "Craterium (+https://github.com/Craterium/Craterium)"

type AddonScanParams struct {
	Dir string `json:"dir"`
	// Known is the previous scan the panel kept: a jar with the same name,
	// size and modification time keeps its hashes instead of being read
	// again. Agents before this field hash every jar.
	Known []AddonJar `json:"known,omitempty"`
}

// AddonJar is one jar in plugins/ or mods/. Name is the file name on disk
// (with ".disabled" for disabled ones).
type AddonJar struct {
	Name    string    `json:"name"`
	Enabled bool      `json:"enabled"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	SHA1    string    `json:"sha1"`
	SHA256  string    `json:"sha256"`
	SHA512  string    `json:"sha512"`
}

type AddonScan struct {
	Dir  string     `json:"dir"`
	Jars []AddonJar `json:"jars"`
	// Truncated: more than MaxAddonFiles jars; the rest are not listed.
	Truncated bool `json:"truncated,omitempty"`
}

// AddonFetchParams downloads URL into Dir/Name. At least one of SHA512 and
// SHA256 is required; every hash given must match. Replace names a jar in
// Dir that the new file takes the place of (an update); it is removed after
// the new file is in place, and a disabled one stays disabled.
type AddonFetchParams struct {
	Dir     string `json:"dir"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Size    int64  `json:"size,omitempty"`
	SHA1    string `json:"sha1,omitempty"`
	SHA256  string `json:"sha256,omitempty"`
	SHA512  string `json:"sha512,omitempty"`
	Replace string `json:"replace,omitempty"`
}

type AddonFetchResult struct {
	Name   string `json:"name"` // as written (".disabled" kept from Replace)
	Size   int64  `json:"size"`
	SHA512 string `json:"sha512"`
	SHA256 string `json:"sha256"`
	// Already: the same file was there; nothing was downloaded.
	Already bool `json:"already,omitempty"`
}

type AddonToggleParams struct {
	Dir     string `json:"dir"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
}

type AddonNameParams struct {
	Dir  string `json:"dir"`
	Name string `json:"name"`
}

type AddonToggleResult struct {
	Name string `json:"name"`
}

func addonOp(ctx context.Context, root *os.Root, op string, raw []byte) (any, error) {
	switch op {
	case OpAddonScan:
		in, err := decode[AddonScanParams](raw)
		if err != nil {
			return nil, err
		}
		return scanAddons(root, in.Dir, in.Known)
	case OpAddonFetch:
		in, err := decode[AddonFetchParams](raw)
		if err != nil {
			return nil, err
		}
		return fetchAddon(ctx, root, in)
	case OpAddonToggle:
		in, err := decode[AddonToggleParams](raw)
		if err != nil {
			return nil, err
		}
		return toggleAddon(root, in)
	case OpAddonRemove:
		in, err := decode[AddonNameParams](raw)
		if err != nil {
			return nil, err
		}
		if err := addonJar(root, in.Dir, in.Name); err != nil {
			return nil, err
		}
		if err := root.Remove(in.Dir + "/" + in.Name); err != nil {
			return nil, err
		}
		return AddonToggleResult{Name: in.Name}, nil
	}
	return nil, fail(CodeNotFound, "No such file operation %q (update the agent).", op)
}

func checkAddonDir(dir string) error {
	if !slices.Contains(AddonDirs, dir) {
		return fail(CodeBadRequest, "Plugins and mods live in plugins/ or mods/.")
	}
	return nil
}

// IsJarName reports whether name is a plain jar file name (enabled or
// disabled) that addon operations may touch.
func IsJarName(name string) bool {
	lower := strings.ToLower(strings.TrimSuffix(name, disabledSuffix))
	return name != "" && len(name) <= 200 && name == path.Base(name) && !strings.ContainsAny(name, "/\\:\x00") &&
		!strings.HasPrefix(name, ".") && strings.HasSuffix(lower, ".jar") && len(lower) > len(".jar")
}

// addonJar checks that dir/name is an existing regular jar file.
func addonJar(root *os.Root, dir, name string) error {
	if err := checkAddonDir(dir); err != nil {
		return err
	}
	if !IsJarName(name) {
		return fail(CodeBadRequest, "%q is not a jar file name.", name)
	}
	fi, err := root.Lstat(dir + "/" + name)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fail(CodeUnprocessable, "%s is not a regular file.", name)
	}
	return nil
}

func scanAddons(root *os.Root, dir string, known []AddonJar) (AddonScan, error) {
	res := AddonScan{Dir: dir, Jars: []AddonJar{}}
	if err := checkAddonDir(dir); err != nil {
		return res, err
	}
	prev := make(map[string]AddonJar, len(known))
	for _, k := range known {
		if k.SHA1 != "" && k.SHA256 != "" && k.SHA512 != "" {
			prev[k.Name] = k
		}
	}
	list, err := files.List(root, dir)
	if errors.Is(err, files.ErrNotFound) {
		return res, nil // not created yet
	}
	if err != nil {
		return res, err
	}
	for _, e := range list {
		if e.Type != "file" || !IsJarName(e.Name) || e.Size > MaxAddonSize {
			continue
		}
		if len(res.Jars) == MaxAddonFiles {
			res.Truncated = true
			break
		}
		if k, ok := prev[e.Name]; ok && k.Size == e.Size && k.ModTime.Equal(e.ModTime) {
			k.Enabled = !strings.HasSuffix(e.Name, disabledSuffix)
			res.Jars = append(res.Jars, k) // unchanged since the last scan
			continue
		}
		h, err := hashFile(root, e.Path)
		if err != nil {
			continue // vanished or unreadable: skip it
		}
		res.Jars = append(res.Jars, AddonJar{
			Name: e.Name, Enabled: !strings.HasSuffix(e.Name, disabledSuffix), Size: e.Size, ModTime: e.ModTime,
			SHA1: h.sum(0), SHA256: h.sum(1), SHA512: h.sum(2),
		})
	}
	return res, nil
}

// hashes computes sha1, sha256 and sha512 and counts the bytes.
type hashes struct {
	h [3]hash.Hash
	n int64
}

func newHashes() *hashes { return &hashes{h: [3]hash.Hash{sha1.New(), sha256.New(), sha512.New()}} }

func (h *hashes) Write(p []byte) (int, error) {
	for _, x := range h.h {
		x.Write(p)
	}
	h.n += int64(len(p))
	return len(p), nil
}

func (h *hashes) sum(i int) string { return hex.EncodeToString(h.h[i].Sum(nil)) }

func hashFile(root *os.Root, p string) (*hashes, error) {
	f, err := root.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := newHashes()
	_, err = io.Copy(h, io.LimitReader(f, MaxAddonSize+1))
	return h, err
}

// matches compares the given (non-empty) expected hashes with h.
func (in AddonFetchParams) matches(h *hashes) bool {
	ok := true
	for i, want := range []string{in.SHA1, in.SHA256, in.SHA512} {
		if want != "" && !strings.EqualFold(want, h.sum(i)) {
			ok = false
		}
	}
	return ok
}

func checkAddonURL(u *url.URL) error {
	if u.Scheme != "https" {
		return fail(CodeUnprocessable, "Downloads must use https.")
	}
	if u.User != nil || !slices.Contains(AddonHosts, strings.ToLower(u.Hostname())) {
		return fail(CodeUnprocessable, "Downloads from %s are not allowed.", u.Hostname())
	}
	return nil
}

func fetchAddon(ctx context.Context, root *os.Root, in AddonFetchParams) (AddonFetchResult, error) {
	var res AddonFetchResult
	if err := checkAddonDir(in.Dir); err != nil {
		return res, err
	}
	if !IsJarName(in.Name) || strings.HasSuffix(in.Name, disabledSuffix) {
		return res, fail(CodeBadRequest, "%q is not a jar file name.", in.Name)
	}
	if !isHex(in.SHA512, 128) && !isHex(in.SHA256, 64) {
		return res, fail(CodeUnprocessable, "The download has no sha512 or sha256 to check it against.")
	}
	if (in.SHA1 != "" && !isHex(in.SHA1, 40)) || (in.SHA256 != "" && !isHex(in.SHA256, 64)) || (in.SHA512 != "" && !isHex(in.SHA512, 128)) {
		return res, fail(CodeBadRequest, "Malformed hash.")
	}
	if in.Size > MaxAddonSize {
		return res, fail(CodeUnprocessable, "The file is larger than %d MB.", MaxAddonSize>>20)
	}
	u, err := url.Parse(in.URL)
	if err != nil {
		return res, fail(CodeBadRequest, "Bad download address.")
	}
	if err := checkAddonURL(u); err != nil {
		return res, err
	}
	name := in.Name
	if in.Replace != "" {
		if err := addonJar(root, in.Dir, in.Replace); err != nil {
			return res, err
		}
		if strings.HasSuffix(in.Replace, disabledSuffix) {
			name += disabledSuffix
		}
	}
	target := in.Dir + "/" + name
	// the same file may be there already (installed by hand, or a repeated click)
	for _, n := range []string{in.Name, in.Name + disabledSuffix} {
		if fi, err := root.Lstat(in.Dir + "/" + n); err == nil {
			if fi.Mode().IsRegular() {
				if h, err := hashFile(root, in.Dir+"/"+n); err == nil && in.matches(h) {
					if in.Replace != "" && in.Replace != n {
						_ = root.Remove(in.Dir + "/" + in.Replace)
					}
					return AddonFetchResult{Name: n, Size: fi.Size(), SHA512: h.sum(2), SHA256: h.sum(1), Already: true}, nil
				}
			}
			if n != in.Replace {
				return res, fail(CodeConflict, "A different file named %s is already in %s/. Remove or rename it first.", n, in.Dir)
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, AddonFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return res, err
	}
	req.Header.Set("User-Agent", UserAgent)
	client := *AddonClient
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return checkAddonURL(r.URL)
	}
	resp, err := client.Do(req)
	if err != nil {
		var fe *Error
		if errors.As(err, &fe) {
			return res, fe
		}
		return res, fail(CodeUnprocessable, "The download failed: %v.", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return res, fail(CodeUnprocessable, "The download failed: %s.", resp.Status)
	}
	if resp.ContentLength > MaxAddonSize || (in.Size > 0 && resp.ContentLength > 0 && resp.ContentLength != in.Size) {
		return res, fail(CodeUnprocessable, "The download has an unexpected size (%d bytes).", resp.ContentLength)
	}
	h := newHashes()
	replace := in.Replace == name
	total := resp.ContentLength
	if total <= 0 {
		total = in.Size
	}
	// the bytes downloaded go to the context's progress reporter, if any
	meter := progress.FromContext(ctx, "Downloading "+in.Name, progress.Bytes, max(total, 0))
	var body io.Reader = resp.Body
	if meter.Active() {
		meter.Flush()
		body = meter.Reader(body)
	}
	n, err := files.Place(root, target, io.TeeReader(body, h), MaxAddonSize, replace, func() error {
		if in.Size > 0 && in.Size != h.n {
			return fail(CodeUnprocessable, "The download has an unexpected size.")
		}
		if !in.matches(h) {
			return fail(CodeUnprocessable, "The downloaded file does not match its checksum. Nothing was installed.")
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, files.ErrExists) {
			return res, fail(CodeConflict, "A file named %s appeared in %s/ meanwhile.", name, in.Dir)
		}
		var fe *Error
		if errors.As(err, &fe) {
			return res, fe
		}
		if ctx.Err() != nil {
			return res, fail(CodeUnprocessable, "The download took too long or was cancelled.")
		}
		return res, err
	}
	if in.Replace != "" && in.Replace != name {
		if err := root.Remove(in.Dir + "/" + in.Replace); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return res, fail(CodeUnprocessable, "%s is installed, but the old file %s could not be removed: %v.", name, in.Replace, err)
		}
	}
	meter.Finish()
	return AddonFetchResult{Name: name, Size: n, SHA512: h.sum(2), SHA256: h.sum(1)}, nil
}

func toggleAddon(root *os.Root, in AddonToggleParams) (AddonToggleResult, error) {
	if err := addonJar(root, in.Dir, in.Name); err != nil {
		return AddonToggleResult{}, err
	}
	base := strings.TrimSuffix(in.Name, disabledSuffix)
	to := base
	if !in.Enabled {
		to = base + disabledSuffix
	}
	if to == in.Name {
		return AddonToggleResult{Name: to}, nil
	}
	if err := files.Rename(root, in.Dir+"/"+in.Name, in.Dir+"/"+to); err != nil {
		if errors.Is(err, files.ErrExists) {
			return AddonToggleResult{}, fail(CodeConflict, "%s already exists in %s/.", to, in.Dir)
		}
		return AddonToggleResult{}, err
	}
	return AddonToggleResult{Name: to}, nil
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
