package privacy

import (
	"archive/zip"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// What a server keeps about a player, and where:
//   - files named after their UUID anywhere in the folder: playerdata,
//     stats and advancements of every world, and plugin data such as
//     Essentials' userdata (found with the files search)
//   - entries in whitelist.json, ops.json, banned-players.json and
//     usercache.json
//   - lines in the log files (logs/*.log.gz, logs/latest.log): joins with
//     the address, chat, commands
//
// Not covered, and said so in the export and the UI: backups (they expire
// by the backup retention), block data in the world (signs, books, owned
// pets), and plugin databases (MySQL/SQLite inside a plugin).

// UserCache is the file where Minecraft keeps the names and UUIDs it saw.
const UserCache = "usercache.json"

// listFiles are the list files checked for entries of the player.
var listFiles = []string{players.FileWhitelist, players.FileOps, players.FileBanned, UserCache}

// Identity is a player as found on the servers: every name and UUID that
// belongs to them (a renamed player has several names; an offline-mode server
// gives them a UUID of its own).
type Identity struct {
	Names []string `json:"names"`
	UUIDs []string `json:"uuids"`
}

var (
	nameRe = regexp.MustCompile(`^[.A-Za-z0-9_]{1,17}$`) // "." is Floodgate's prefix for Bedrock players
	uuidRe = regexp.MustCompile(`^(?i)[0-9a-f]{8}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{4}-?[0-9a-f]{12}$`)
)

// ErrBadPlayer: the query is neither a Minecraft name nor a UUID.
var ErrBadPlayer = errors.New("enter a Minecraft name (up to 16 letters, digits and _) or a UUID")

// ParseQuery starts an identity from what an admin typed: a UUID, or a name
// (which also stands for its offline-mode UUID).
func ParseQuery(q string) (Identity, error) {
	q = strings.TrimSpace(q)
	id := Identity{Names: []string{}, UUIDs: []string{}}
	switch {
	case uuidRe.MatchString(q):
		id.AddUUID(q)
	case nameRe.MatchString(q):
		id.AddName(q)
		id.AddUUID(OfflineUUID(q))
	default:
		return id, ErrBadPlayer
	}
	return id, nil
}

// AddName adds a name (any case counts as the same name).
func (id *Identity) AddName(n string) {
	if n != "" && !slices.ContainsFunc(id.Names, func(x string) bool { return strings.EqualFold(x, n) }) {
		id.Names = append(id.Names, n)
	}
}

// AddUUID adds a UUID (with or without dashes).
func (id *Identity) AddUUID(u string) {
	if u = dashed(u); u != "" && !slices.Contains(id.UUIDs, u) {
		id.UUIDs = append(id.UUIDs, u)
	}
}

// Has reports whether a list entry (name, UUID) is the player's: by UUID
// when the entry has one, else by name.
func (id Identity) Has(name, uuid string) bool { return id.has(entry{UUID: uuid, Name: name}) }

// dashed formats a UUID with dashes, lower case.
func dashed(u string) string {
	u = strings.ToLower(strings.ReplaceAll(u, "-", ""))
	if len(u) != 32 {
		return u
	}
	return u[0:8] + "-" + u[8:12] + "-" + u[12:16] + "-" + u[16:20] + "-" + u[20:]
}

// OfflineUUID is the UUID an offline-mode server gives name (Java's
// UUID.nameUUIDFromBytes("OfflinePlayer:"+name)).
func OfflineUUID(name string) string {
	h := md5.Sum([]byte("OfflinePlayer:" + name))
	h[6] = h[6]&0x0f | 0x30
	h[8] = h[8]&0x3f | 0x80
	return dashed(fmt.Sprintf("%x", h[:]))
}

type entry struct {
	UUID string `json:"uuid"`
	Name string `json:"name"`
}

// ServerReport is what one server keeps about the player.
type ServerReport struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Running    bool   `json:"running"`
	// Files and folders named after the player's UUID.
	Files []files.Entry `json:"files"`
	// Lists: the list files with an entry of the player.
	Lists []string `json:"lists"`
	// Logs: the log files there are (scanned on export and erase only).
	Logs  int    `json:"logs"`
	Error string `json:"error,omitempty"`
}

// Report is the answer of Find.
type Report struct {
	Player  Identity       `json:"player"`
	Servers []ServerReport `json:"servers"`
}

func (s *Service) runtime(v *store.Server) (Runtime, error) {
	rt := s.nodes(v.NodeID)
	if rt == nil {
		return nil, errors.New("the node is not connected")
	}
	return rt, nil
}

func readText(ctx context.Context, rt Runtime, id, p string) (string, error) {
	var tf fileops.TextFile
	err := rt.FileOp(ctx, id, fileops.OpRead, fileops.PathParams{Path: p}, &tf)
	var fe *fileops.Error
	if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
		return "", nil
	}
	return tf.Content, err
}

// Resolve finds every name and UUID of the player q (a name or a UUID) in the
// list files of servers. A name always also stands for its offline-mode UUID.
func (s *Service) Resolve(ctx context.Context, servers []*store.Server, q string) (Identity, error) {
	id, err := ParseQuery(q)
	if err != nil {
		return id, err
	}
	addName, addUUID := id.AddName, id.AddUUID
	// two rounds: a UUID leads to names, a name to UUIDs
	for range 2 {
		s.resolveKnown(ctx, &id, addName, addUUID)
		for _, v := range servers {
			rt, err := s.runtime(v)
			if err != nil {
				continue
			}
			for _, f := range listFiles {
				text, err := readText(ctx, rt, v.ID, f)
				if err != nil || text == "" {
					continue
				}
				var list []entry
				if json.Unmarshal([]byte(text), &list) != nil {
					continue
				}
				for _, e := range list {
					if e.UUID == "" {
						continue
					}
					if slices.Contains(id.UUIDs, dashed(e.UUID)) || slices.ContainsFunc(id.Names, func(n string) bool { return strings.EqualFold(n, e.Name) }) {
						addUUID(e.UUID)
						addName(e.Name)
					}
				}
			}
		}
	}
	return id, nil
}

// Find reports what servers keep about the player q.
func (s *Service) Find(ctx context.Context, servers []*store.Server, q string) (*Report, error) {
	id, err := s.Resolve(ctx, servers, q)
	if err != nil {
		return nil, err
	}
	rep := &Report{Player: id, Servers: []ServerReport{}}
	for _, v := range servers {
		rep.Servers = append(rep.Servers, s.inspect(ctx, v, id))
	}
	return rep, nil
}

func (s *Service) inspect(ctx context.Context, v *store.Server, id Identity) ServerReport {
	r := ServerReport{ServerID: v.ID, ServerName: v.Name, Files: []files.Entry{}, Lists: []string{}}
	rt, err := s.runtime(v)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	st, _ := rt.Status(v.ID)
	r.Running = st != serverrt.StateStopped && st != serverrt.StateCrashed && st != serverrt.StateFailed
	for _, u := range id.UUIDs {
		// files are named with the dashed UUID; a few plugins drop the dashes
		for _, q := range []string{u, strings.ReplaceAll(u, "-", "")} {
			var res fileops.SearchResult
			if err := rt.FileOp(ctx, v.ID, fileops.OpSearch, fileops.SearchParams{Q: q}, &res); err != nil {
				r.Error = err.Error()
				return r
			}
			for _, e := range res.Entries {
				if !slices.ContainsFunc(r.Files, func(x files.Entry) bool { return x.Path == e.Path || strings.HasPrefix(e.Path, x.Path+"/") }) {
					r.Files = append(r.Files, e)
				}
			}
		}
	}
	for _, f := range listFiles {
		text, err := readText(ctx, rt, v.ID, f)
		if err != nil || text == "" {
			continue
		}
		var list []entry
		if json.Unmarshal([]byte(text), &list) == nil && slices.ContainsFunc(list, id.has) {
			r.Lists = append(r.Lists, f)
		}
	}
	logs, _ := logFiles(ctx, rt, v.ID)
	r.Logs = len(logs)
	return r
}

func (id Identity) has(e entry) bool {
	return e.UUID != "" && slices.Contains(id.UUIDs, dashed(e.UUID)) ||
		e.UUID == "" && slices.ContainsFunc(id.Names, func(n string) bool { return strings.EqualFold(n, e.Name) })
}

// logFiles lists the log files of a server: rotated and the live one.
func logFiles(ctx context.Context, rt Runtime, serverID string) ([]files.Entry, error) {
	var ls fileops.Listing
	err := rt.FileOp(ctx, serverID, fileops.OpList, fileops.PathParams{Path: LogDir}, &ls)
	var fe *fileops.Error
	if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []files.Entry
	for _, e := range ls.Entries {
		if e.Type == "file" && (strings.HasSuffix(e.Name, ".log.gz") || strings.HasSuffix(e.Name, ".log")) {
			e.Path = path.Join(LogDir, e.Name)
			out = append(out, e)
		}
	}
	return out, nil
}

// matcher finds the player in a log line.
type matcher struct {
	re *regexp.Regexp
}

// ipRe finds IPv4 and IPv6 addresses (with a port). IPv6 needs "::" or six
// groups or more, so log times like 12:34:56 stay.
var ipRe = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}(?::\d+)?\b|(?:[0-9a-fA-F]{1,4}:){5,7}[0-9a-fA-F]{1,4}|[0-9a-fA-F:]*[0-9a-fA-F]::[0-9a-fA-F:]*|::[0-9a-fA-F]+[0-9a-fA-F:]*`)

func newMatcher(id Identity) *matcher {
	var alts []string
	for _, n := range id.Names {
		alts = append(alts, regexp.QuoteMeta(n))
	}
	for _, u := range id.UUIDs {
		alts = append(alts, regexp.QuoteMeta(u), regexp.QuoteMeta(strings.ReplaceAll(u, "-", "")))
	}
	// names are matched whole (a "_" or a letter next to it makes another name)
	return &matcher{re: regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(` + strings.Join(alts, "|") + `)(?:$|[^A-Za-z0-9_])`)}
}

func (m *matcher) match(line string) bool { return m.re.MatchString(line) }

// redact replaces the player's names and UUIDs in line, and every address in
// it (a join line holds the player's IP).
func (m *matcher) redact(line string) string {
	line = m.re.ReplaceAllStringFunc(line, func(s string) string {
		sub := m.re.FindStringSubmatchIndex(s)
		return s[:sub[2]] + "[erased]" + s[sub[3]:]
	})
	return ipRe.ReplaceAllString(line, "[ip]")
}

// maxLogScan bounds the log data read per server (uncompressed).
const maxLogScan = 2 << 30

// download fetches one file of the server into a temporary file.
func download(ctx context.Context, rt Runtime, serverID, p string) (*os.File, error) {
	f, err := os.CreateTemp("", "craterium-privacy-*")
	if err != nil {
		return nil, err
	}
	os.Remove(f.Name()) // unlinked: gone when closed
	if err := rt.Download(ctx, serverID, []string{p}, f); err != nil {
		f.Close()
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// openLog returns a reader of the log's lines (gunzipped).
func openLog(f *os.File, name string) (io.Reader, error) {
	if strings.HasSuffix(name, ".gz") {
		return gzip.NewReader(f)
	}
	return f, nil
}

// scanLog calls fn with every line of the log that mentions the player.
func scanLog(r io.Reader, m *matcher, budget *int64, fn func(n int, line string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	n := 0
	for sc.Scan() {
		n++
		*budget -= int64(len(sc.Bytes()) + 1)
		if *budget < 0 {
			return errLogBudget
		}
		if line := sc.Text(); m.match(line) {
			fn(n, line)
		}
	}
	return sc.Err()
}

var errLogBudget = errors.New("the logs are too large to scan completely")

// ---- export ----

// Export writes a zip of what servers keep about the player: the files
// named after them, their entries in the list files, and the log lines
// that mention them.
func (s *Service) Export(ctx context.Context, servers []*store.Server, id Identity, w io.Writer) error {
	zw := &stampedZip{Writer: zip.NewWriter(w), at: s.now()}
	m := newMatcher(id)
	readme, _ := zw.Create("README.txt")
	fmt.Fprintf(readme, "Data about the Minecraft player %s (UUID %s), exported by Craterium on %s.\n\n"+
		"One folder per server:\n"+
		"  files/      files named after the player's UUID (player data, statistics, advancements, plugin data)\n"+
		"  lists.json  the player's entries in whitelist.json, ops.json, banned-players.json and usercache.json\n"+
		"  logs.txt    every line of the server's log files that mentions the player\n\n"+
		"known_players.json (at the top): when the panel's proxy saw the player join each server\n"+
		"(its bot protection lets known players in while the network is under attack).\n"+
		"sessions.json (at the top): when the player was on each server, as the panel's proxy saw it.\n\n"+
		"Not included: backups, block data in the worlds (signs, books, pets) and plugin databases.\n",
		strings.Join(id.Names, ", "), strings.Join(id.UUIDs, ", "), s.now().UTC().Format(time.RFC3339))
	if err := s.exportKnown(ctx, zw, servers, id); err != nil {
		return err
	}
	if err := s.exportSessions(ctx, zw, servers, id); err != nil {
		return err
	}
	for _, v := range servers {
		dir := folderName(v)
		rep := s.inspect(ctx, v, id)
		if rep.Error != "" {
			f, _ := zw.Create(dir + "/ERROR.txt")
			fmt.Fprintf(f, "This server could not be read: %s\n", rep.Error)
			continue
		}
		rt, _ := s.runtime(v)
		for _, e := range rep.Files {
			name := dir + "/files/" + e.Path
			if e.Type == "dir" {
				name += ".zip"
			}
			f, err := zw.Create(name)
			if err != nil {
				return err
			}
			if err := rt.Download(ctx, v.ID, []string{e.Path}, f); err != nil {
				return fmt.Errorf("%s: %s: %w", v.Name, e.Path, err)
			}
		}
		lists := map[string][]json.RawMessage{}
		for _, lf := range rep.Lists {
			text, _ := readText(ctx, rt, v.ID, lf)
			var raw []json.RawMessage
			if json.Unmarshal([]byte(text), &raw) != nil {
				continue
			}
			for _, r := range raw {
				var e entry
				if json.Unmarshal(r, &e) == nil && id.has(e) {
					lists[lf] = append(lists[lf], r)
				}
			}
		}
		if len(lists) > 0 {
			f, _ := zw.Create(dir + "/lists.json")
			enc := json.NewEncoder(f)
			enc.SetIndent("", "  ")
			enc.Encode(lists)
		}
		if err := s.exportLogs(ctx, zw, rt, v, dir, m); err != nil {
			return err
		}
	}
	return zw.Close()
}

func (s *Service) exportLogs(ctx context.Context, zw *stampedZip, rt Runtime, v *store.Server, dir string, m *matcher) error {
	logs, err := logFiles(ctx, rt, v.ID)
	if err != nil || len(logs) == 0 {
		return nil
	}
	slices.SortFunc(logs, func(a, b files.Entry) int { return strings.Compare(a.Name, b.Name) })
	var out io.Writer
	budget := int64(maxLogScan)
	for _, e := range logs {
		f, err := download(ctx, rt, v.ID, e.Path)
		if err != nil {
			return fmt.Errorf("%s: %s: %w", v.Name, e.Path, err)
		}
		r, err := openLog(f, e.Name)
		if err == nil {
			err = scanLog(r, m, &budget, func(n int, line string) {
				if out == nil {
					out, _ = zw.Create(dir + "/logs.txt")
				}
				fmt.Fprintf(out, "%s:%d: %s\n", e.Path, n, line)
			})
		}
		f.Close()
		if errors.Is(err, errLogBudget) {
			w, _ := zw.Create(dir + "/logs-INCOMPLETE.txt")
			fmt.Fprintf(w, "The logs of this server are larger than %d GB; only the first part was searched.\n", maxLogScan>>30)
			return nil
		}
		// a damaged archive is skipped, not the whole export
	}
	return nil
}

// stampedZip dates every entry (zip.Writer.Create leaves them in 1980).
type stampedZip struct {
	*zip.Writer
	at time.Time
}

func (z *stampedZip) Create(name string) (io.Writer, error) {
	return z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: z.at})
}

func folderName(v *store.Server) string {
	n := strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r < 32 {
			return '_'
		}
		return r
	}, v.Name)
	return n + " (" + v.ID + ")"
}

// ---- erase ----

// EraseOptions choose what Erase removes besides files and list entries.
type EraseOptions struct {
	// Bans also removes the player from banned-players.json. Off by default:
	// keeping a ban can be a legitimate interest.
	Bans bool `json:"bans"`
	// Logs rewrites the log files: names, UUIDs and addresses on the lines
	// that mention the player become [erased] and [ip].
	Logs bool `json:"logs"`
}

// EraseResult is what Erase did on one server.
type EraseResult struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	Files      int    `json:"files"`
	Entries    int    `json:"entries"`
	LogFiles   int    `json:"log_files"`
	LogLines   int    `json:"log_lines"`
	// Skipped: why nothing was done ("" = done)
	Skipped string `json:"skipped,omitempty"`
	Error   string `json:"error,omitempty"`
}

// ErrRunning: a server must be stopped while its files are erased, since a
// running server rewrites its lists and the data of online players.
var ErrRunning = errors.New("running: stop it first, a running server writes these files back")

// Erase removes what servers keep about the player. Running servers are
// skipped (ErrRunning in their result).
func (s *Service) Erase(ctx context.Context, servers []*store.Server, id Identity, o EraseOptions) []EraseResult {
	out := []EraseResult{}
	m := newMatcher(id)
	for _, v := range servers {
		r := EraseResult{ServerID: v.ID, ServerName: v.Name}
		rep := s.inspect(ctx, v, id)
		switch {
		case rep.Error != "":
			r.Error = rep.Error
		case rep.Running:
			r.Skipped = ErrRunning.Error()
		default:
			if err := s.erase(ctx, v, id, m, o, rep, &r); err != nil {
				r.Error = err.Error()
			}
		}
		out = append(out, r)
	}
	return out
}

func (s *Service) erase(ctx context.Context, v *store.Server, id Identity, m *matcher, o EraseOptions, rep ServerReport, r *EraseResult) error {
	rt, err := s.runtime(v)
	if err != nil {
		return err
	}
	if len(rep.Files) > 0 {
		paths := make([]string, 0, len(rep.Files))
		for _, e := range rep.Files {
			paths = append(paths, e.Path)
		}
		if err := rt.FileOp(ctx, v.ID, fileops.OpAction, fileops.ActionParams{Action: "delete", Paths: paths}, nil); err != nil {
			return fmt.Errorf("delete files: %w", err)
		}
		r.Files = len(paths)
	}
	for _, lf := range rep.Lists {
		if lf == players.FileBanned && !o.Bans {
			continue
		}
		var tf fileops.TextFile
		if err := rt.FileOp(ctx, v.ID, fileops.OpRead, fileops.PathParams{Path: lf}, &tf); err != nil {
			return fmt.Errorf("%s: %w", lf, err)
		}
		var raw []json.RawMessage
		if err := json.Unmarshal([]byte(tf.Content), &raw); err != nil {
			continue
		}
		keep := raw[:0]
		for _, x := range raw {
			var e entry
			if json.Unmarshal(x, &e) == nil && id.has(e) {
				r.Entries++
				continue
			}
			keep = append(keep, x)
		}
		b, _ := json.MarshalIndent(keep, "", "  ")
		if err := rt.FileOp(ctx, v.ID, fileops.OpWrite, fileops.WriteParams{Path: lf, Content: string(b) + "\n", BaseSHA256: tf.SHA256}, nil); err != nil {
			return fmt.Errorf("%s: %w", lf, err)
		}
	}
	if o.Logs {
		return s.eraseLogs(ctx, rt, v, m, r)
	}
	return nil
}

func (s *Service) eraseLogs(ctx context.Context, rt Runtime, v *store.Server, m *matcher, r *EraseResult) error {
	logs, err := logFiles(ctx, rt, v.ID)
	if err != nil {
		return err
	}
	budget := int64(maxLogScan)
	for _, e := range logs {
		n, err := s.redactLog(ctx, rt, v.ID, e, m, &budget)
		if errors.Is(err, errLogBudget) {
			return fmt.Errorf("logs: %w (%d files done)", err, r.LogFiles)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", e.Path, err)
		}
		if n > 0 {
			r.LogFiles++
			r.LogLines += n
		}
	}
	return nil
}

// redactLog rewrites one log file when it mentions the player.
func (s *Service) redactLog(ctx context.Context, rt Runtime, serverID string, e files.Entry, m *matcher, budget *int64) (int, error) {
	f, err := download(ctx, rt, serverID, e.Path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	r, err := openLog(f, e.Name)
	if err != nil {
		return 0, nil // not a gzip file after all: leave it
	}
	hits := 0
	if err := scanLog(r, m, budget, func(int, string) { hits++ }); err != nil || hits == 0 {
		return 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}
	if r, err = openLog(f, e.Name); err != nil {
		return 0, err
	}
	pr, pw := io.Pipe()
	go func() {
		var w io.Writer = pw
		var gz *gzip.Writer
		if strings.HasSuffix(e.Name, ".gz") {
			gz = gzip.NewWriter(pw)
			w = gz
		}
		bw := bufio.NewWriter(w)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			line := sc.Text()
			if m.match(line) {
				line = m.redact(line)
			}
			bw.WriteString(line)
			bw.WriteByte('\n')
		}
		err := sc.Err()
		if ferr := bw.Flush(); err == nil {
			err = ferr
		}
		if gz != nil {
			if cerr := gz.Close(); err == nil {
				err = cerr
			}
		}
		pw.CloseWithError(err)
	}()
	if _, err := rt.Upload(ctx, serverID, e.Path, pr); err != nil {
		pr.CloseWithError(err)
		return 0, err
	}
	return hits, nil
}
