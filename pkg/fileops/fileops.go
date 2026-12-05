// Package fileops is the file manager, config editor and Code of Conduct of a
// server, as operations on its folder: the panel runs them on its own node,
// the agent runs the same code on remote nodes. Every operation takes and
// returns JSON-friendly values, so it can cross the agent connection.
//
// Permissions, audit logging and request limits stay with the caller (the
// panel's HTTP API); these functions only touch files inside the root.
package fileops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/files"
)

const (
	// MaxUpload bounds one uploaded file.
	MaxUpload = 16 << 30
	// MaxSearchResults bounds a search.
	MaxSearchResults = 200
	// MaxCoCText bounds one Code of Conduct language.
	MaxCoCText = 16 << 10
	cocDir     = "codeofconduct"
	cocKey     = "enable-code-of-conduct"
)

var cocLangRe = regexp.MustCompile(`^[a-z]{2,3}_[a-z]{2,4}$`)

// Operations.
const (
	OpList       = "list"
	OpRead       = "read"
	OpWrite      = "write"
	OpSearch     = "search"
	OpAction     = "action"
	OpStat       = "stat"
	OpConfigList = "config.list"
	OpConfigDoc  = "config.doc"
	OpConfigPut  = "config.put"
	OpCoCGet     = "coc.get"
	OpCoCPut     = "coc.put"
)

// Error codes, mapped to HTTP statuses by the panel.
const (
	CodeNotFound      = "not_found"     // 404
	CodeConflict      = "conflict"      // 409
	CodeBadRequest    = "bad_request"   // 400
	CodeUnprocessable = "unprocessable" // 422
	// CodeQuota: the write would exceed the server's disk quota
	// (ActionParams.MaxBytes). The panel answers 507.
	CodeQuota = "quota"
)

// Error is a user-facing failure with a code.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func fail(code, format string, a ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, a...)}
}

// Classify turns an error from the files package or the OS into an *Error
// with a message that names no host paths.
func Classify(err error) *Error {
	var fe *Error
	if errors.As(err, &fe) {
		return fe
	}
	var qe *files.LimitError
	if errors.As(err, &qe) {
		return &Error{CodeQuota, capitalize(qe.Error()) + ". Free up space or ask an admin to raise the quota."}
	}
	msg := func(e error) string { return capitalize(strings.TrimSuffix(e.Error(), ".")) + "." }
	switch {
	case errors.Is(err, files.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		return &Error{CodeNotFound, "That file or folder does not exist."}
	case errors.Is(err, files.ErrExists):
		return &Error{CodeConflict, msg(err)}
	case errors.Is(err, files.ErrHidden), errors.Is(err, files.ErrBadPath), errors.Is(err, files.ErrRootTouch):
		return &Error{CodeBadRequest, msg(err)}
	}
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		return &Error{CodeUnprocessable, msg(pe.Err)}
	case errors.As(err, &le):
		return &Error{CodeUnprocessable, msg(le.Err)}
	}
	// the files package returns user-facing messages ("that is a folder", ...)
	return &Error{CodeUnprocessable, msg(err)}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Hash is the version tag of a text file's content (sha256, hex).
func Hash(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ---- parameters and results ----

type PathParams struct {
	Path string `json:"path"`
}

type Listing struct {
	Path    string        `json:"path"`
	Entries []files.Entry `json:"entries"`
}

type TextFile struct {
	Entry   files.Entry `json:"entry"`
	Content string      `json:"content"`
	SHA256  string      `json:"sha256"`
}

type WriteParams struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	// BaseSHA256: refuse if the file changed since it was opened (servers
	// rewrite their configs on start and stop). "" skips the check.
	BaseSHA256 string `json:"base_sha256"`
}

type WriteResult struct {
	SHA256 string `json:"sha256"`
}

type SearchParams struct {
	Q string `json:"q"`
}

type SearchResult struct {
	Entries   []files.Entry `json:"entries"`
	Truncated bool          `json:"truncated"`
}

type ActionParams struct {
	Action string   `json:"action"` // mkdir, create, rename, delete, extract, compress
	Path   string   `json:"path"`
	Paths  []string `json:"paths"`
	To     string   `json:"to"`
	// MaxBytes bounds what extract and compress may write (the space left in
	// the server's disk quota); 0 = no bound. An archive that does not fit is
	// refused before anything is written (CodeQuota). Agents built before
	// this field ignore it; the panel then only checks before and after.
	MaxBytes int64 `json:"max_bytes,omitempty"`
}

type ActionResult struct {
	Files int `json:"files,omitempty"` // extract: how many
	// Bytes is what extract wrote; 0 from agents before this field.
	Bytes int64 `json:"bytes,omitempty"`
}

// StatParams/StatResult decide how a download is sent: one regular file as
// is, anything else as a zip.
type StatParams struct {
	Paths []string `json:"paths"`
}

type StatResult struct {
	Zip     bool      `json:"zip"`
	Name    string    `json:"name"` // file name for the download (without .zip)
	Size    int64     `json:"size,omitempty"`
	ModTime time.Time `json:"mod_time,omitzero"`
}

type ConfigList struct {
	Files any `json:"files"`
}

type ConfigDoc struct {
	Doc    any    `json:"doc"`
	SHA256 string `json:"sha256"`
}

type ConfigPutParams struct {
	Path   string         `json:"path"`
	Values map[string]any `json:"values"`
}

type CoCState struct {
	Supported bool              `json:"supported"`
	Enabled   bool              `json:"enabled"`
	Languages map[string]string `json:"languages"`
}

type CoCPutParams struct {
	Enabled   bool              `json:"enabled"`
	Languages map[string]string `json:"languages"`
}

// Do runs one operation on the server folder.
func Do(root *os.Root, op string, params json.RawMessage) (any, error) {
	return DoContext(context.Background(), root, op, params)
}

// DoContext is Do with a context; it stops downloads (addons.fetch) when ctx
// is done.
func DoContext(ctx context.Context, root *os.Root, op string, params json.RawMessage) (any, error) {
	var res any
	var err error
	if strings.HasPrefix(op, "addons.") {
		res, err = addonOp(ctx, root, op, params)
	} else {
		res, err = do(root, op, params)
	}
	if err != nil {
		return nil, Classify(err)
	}
	return res, nil
}

func decode[T any](raw json.RawMessage) (T, error) {
	var v T
	if len(raw) == 0 {
		return v, nil
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fail(CodeBadRequest, "Bad request: %v.", err)
	}
	return v, nil
}

func do(root *os.Root, op string, raw json.RawMessage) (any, error) {
	switch op {
	case OpList:
		in, err := decode[PathParams](raw)
		if err != nil {
			return nil, err
		}
		p, err := files.Clean(in.Path)
		if err != nil {
			return nil, err
		}
		list, err := files.List(root, p)
		if err != nil {
			return nil, err
		}
		return Listing{Path: p, Entries: list}, nil

	case OpRead:
		in, err := decode[PathParams](raw)
		if err != nil {
			return nil, err
		}
		content, entry, err := files.ReadText(root, in.Path)
		if err != nil {
			return nil, err
		}
		return TextFile{Entry: entry, Content: content, SHA256: Hash(content)}, nil

	case OpWrite:
		in, err := decode[WriteParams](raw)
		if err != nil {
			return nil, err
		}
		if !utf8.ValidString(in.Content) {
			return nil, fail(CodeUnprocessable, "The content is not valid UTF-8 text.")
		}
		if in.BaseSHA256 != "" {
			cur, _, err := files.ReadText(root, in.Path)
			if err != nil && !errors.Is(err, files.ErrNotFound) {
				return nil, err
			}
			if (errors.Is(err, files.ErrNotFound) && in.BaseSHA256 != Hash("")) || (err == nil && Hash(cur) != in.BaseSHA256) {
				return nil, fail(CodeConflict, "The file changed on disk since you opened it (the server may have rewritten it). Reload it, then apply your changes again.")
			}
		}
		if err := files.WriteText(root, in.Path, in.Content); err != nil {
			return nil, err
		}
		return WriteResult{SHA256: Hash(in.Content)}, nil

	case OpSearch:
		in, err := decode[SearchParams](raw)
		if err != nil {
			return nil, err
		}
		res, err := files.Search(root, in.Q, MaxSearchResults)
		if err != nil {
			return nil, err
		}
		return SearchResult{Entries: res, Truncated: len(res) >= MaxSearchResults}, nil

	case OpAction:
		in, err := decode[ActionParams](raw)
		if err != nil {
			return nil, err
		}
		return action(root, in)

	case OpStat:
		in, err := decode[StatParams](raw)
		if err != nil {
			return nil, err
		}
		return stat(root, in.Paths)

	case OpConfigList:
		return ConfigList{Files: configedit.Discover(regularFile(root), glob(root))}, nil

	case OpConfigDoc:
		in, err := decode[PathParams](raw)
		if err != nil {
			return nil, err
		}
		p, err := files.Clean(in.Path)
		if err != nil {
			return nil, err
		}
		content, _, err := files.ReadText(root, p)
		if err != nil {
			return nil, err
		}
		doc, err := configedit.Build(p, []byte(content))
		if err != nil {
			return nil, fail(CodeUnprocessable, "This file cannot be shown as a form: %v. Use the editor.", err)
		}
		return ConfigDoc{Doc: doc, SHA256: Hash(content)}, nil

	case OpConfigPut:
		in, err := decode[ConfigPutParams](raw)
		if err != nil {
			return nil, err
		}
		p, err := files.Clean(in.Path)
		if err != nil {
			return nil, err
		}
		content, _, err := files.ReadText(root, p)
		if err != nil {
			return nil, err
		}
		// values apply to the file as it is now: only the listed keys change
		out, err := configedit.Apply(p, []byte(content), in.Values)
		if err != nil {
			return nil, fail(CodeUnprocessable, "%s.", capitalize(err.Error()))
		}
		if err := files.WriteText(root, p, string(out)); err != nil {
			return nil, err
		}
		doc, err := configedit.Build(p, out)
		if err != nil {
			return nil, err
		}
		return ConfigDoc{Doc: doc, SHA256: Hash(string(out))}, nil

	case OpDiskUsage:
		return diskUsage(root)

	case OpWorldScan:
		return ScanWorlds(rootFS{root})

	case OpCoCGet:
		st, _, err := readCoC(root)
		return st, err

	case OpCoCPut:
		in, err := decode[CoCPutParams](raw)
		if err != nil {
			return nil, err
		}
		return putCoC(root, in)
	}
	return nil, fail(CodeNotFound, "No such file operation %q (update the agent).", op)
}

func action(root *os.Root, in ActionParams) (any, error) {
	switch in.Action {
	case "mkdir":
		return ActionResult{}, files.Mkdir(root, in.Path)
	case "create":
		return ActionResult{}, files.CreateFile(root, in.Path)
	case "rename":
		return ActionResult{}, files.Rename(root, in.Path, in.To)
	case "delete":
		if len(in.Paths) == 0 {
			return nil, fail(CodeBadRequest, "Pick at least one file.")
		}
		return ActionResult{}, files.Delete(root, in.Paths)
	case "extract":
		dest := in.To
		if dest == "" {
			dest = path.Dir(in.Path)
		}
		n, b, err := files.ExtractLimit(root, in.Path, dest, in.MaxBytes)
		return ActionResult{Files: n, Bytes: b}, err
	case "compress":
		if len(in.Paths) == 0 || in.To == "" {
			return nil, fail(CodeBadRequest, "Pick files and a name for the archive.")
		}
		return ActionResult{}, files.CompressLimit(root, in.Paths, in.To, in.MaxBytes)
	}
	return nil, fail(CodeNotFound, "No such file action.")
}

func stat(root *os.Root, paths []string) (StatResult, error) {
	if len(paths) == 0 {
		return StatResult{}, fail(CodeBadRequest, "Pick at least one file.")
	}
	for _, p := range paths {
		if _, err := files.Clean(p); err != nil {
			return StatResult{}, err
		}
	}
	res := StatResult{Zip: true}
	if len(paths) == 1 {
		p, _ := files.Clean(paths[0])
		if p != "." {
			fi, err := root.Stat(p)
			if err != nil {
				return res, err
			}
			res.Name = path.Base(p)
			if fi.Mode().IsRegular() {
				res.Zip, res.Size, res.ModTime = false, fi.Size(), fi.ModTime()
			}
		}
	}
	return res, nil
}

// WriteDownload writes what stat described: the file itself, or a zip.
func WriteDownload(root *os.Root, paths []string, w io.Writer) error {
	st, err := stat(root, paths)
	if err != nil {
		return Classify(err)
	}
	if !st.Zip {
		p, _ := files.Clean(paths[0])
		f, err := root.Open(p)
		if err != nil {
			return Classify(err)
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	}
	return files.Zip(root, paths, w)
}

// Upload stores r at p (at most MaxUpload bytes).
func Upload(root *os.Root, p string, r io.Reader) (int64, error) {
	n, err := files.Upload(root, p, r, MaxUpload)
	if err != nil {
		return n, Classify(err)
	}
	return n, nil
}

func regularFile(root *os.Root) func(string) bool {
	return func(p string) bool {
		fi, err := root.Stat(p)
		return err == nil && fi.Mode().IsRegular()
	}
}

// glob lists the files in dir, or with "dir/*" in each subfolder of dir.
func glob(root *os.Root) func(string) []string {
	return func(dir string) []string {
		var out []string
		filesIn := func(d string) {
			list, err := files.List(root, d)
			if err != nil {
				return
			}
			for _, e := range list {
				if e.Type == "file" {
					out = append(out, e.Path)
				}
			}
		}
		if d, ok := strings.CutSuffix(dir, "/*"); ok {
			list, err := files.List(root, d)
			if err != nil {
				return nil
			}
			for _, e := range list {
				if e.Type == "dir" {
					filesIn(e.Path)
				}
			}
			return out
		}
		filesIn(dir)
		return out
	}
}

// ---- Code of Conduct (Minecraft 1.21.9+) ----
//
// Files live in codeofconduct/<language>.txt; server.properties has
// enable-code-of-conduct. A server.properties without that key is an older
// version that does not support it.

func readCoC(root *os.Root) (CoCState, []byte, error) {
	st := CoCState{Languages: map[string]string{}}
	props, err := root.ReadFile("server.properties")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return st, nil, err
	}
	for _, e := range configedit.ParseProperties(props) {
		if e.Key == cocKey {
			st.Supported = true
			st.Enabled = strings.EqualFold(strings.TrimSpace(e.Value), "true")
		}
	}
	list, err := files.List(root, cocDir)
	if err != nil && !errors.Is(err, files.ErrNotFound) {
		return st, nil, err
	}
	for _, e := range list {
		lang, ok := strings.CutSuffix(e.Name, ".txt")
		if !ok || e.Type != "file" || !cocLangRe.MatchString(lang) {
			continue
		}
		if text, _, err := files.ReadText(root, e.Path); err == nil {
			st.Languages[lang] = text
		}
	}
	return st, props, nil
}

// putCoC replaces the set of languages: listed ones are written, missing ones deleted.
func putCoC(root *os.Root, in CoCPutParams) (CoCState, error) {
	if len(in.Languages) > 64 {
		return CoCState{}, fail(CodeUnprocessable, "Too many languages.")
	}
	for lang, text := range in.Languages {
		switch {
		case !cocLangRe.MatchString(lang):
			return CoCState{}, fail(CodeUnprocessable, "%q is not a Minecraft language code like en_us.", lang)
		case len(text) > MaxCoCText:
			return CoCState{}, fail(CodeUnprocessable, "The %s text is longer than %d KB.", lang, MaxCoCText>>10)
		case !utf8.ValidString(text):
			return CoCState{}, fail(CodeUnprocessable, "The text is not valid UTF-8.")
		}
	}
	cur, props, err := readCoC(root)
	if err != nil {
		return CoCState{}, err
	}
	if !cur.Supported {
		return CoCState{}, fail(CodeConflict, "This server version has no Code of Conduct setting (it needs Minecraft 1.21.9 or newer). Start it once after updating so server.properties lists enable-code-of-conduct.")
	}
	if in.Enabled && len(in.Languages) == 0 {
		return CoCState{}, fail(CodeUnprocessable, "Add text in at least one language before turning the Code of Conduct on.")
	}
	for lang := range cur.Languages {
		if _, keep := in.Languages[lang]; !keep {
			if err := files.Delete(root, []string{cocDir + "/" + lang + ".txt"}); err != nil {
				return CoCState{}, err
			}
		}
	}
	langs := make([]string, 0, len(in.Languages))
	for l := range in.Languages {
		langs = append(langs, l)
	}
	sort.Strings(langs)
	for _, lang := range langs {
		if err := files.WriteText(root, cocDir+"/"+lang+".txt", in.Languages[lang]); err != nil {
			return CoCState{}, err
		}
	}
	if in.Enabled != cur.Enabled {
		out := configedit.SetProperties(props, map[string]string{cocKey: fmt.Sprint(in.Enabled)})
		if err := files.WriteText(root, "server.properties", string(out)); err != nil {
			return CoCState{}, err
		}
	}
	st, _, err := readCoC(root)
	return st, err
}
