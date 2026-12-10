package privacy

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
)

// Anonymising a test copy (internal/httpapi transfer.go, "Anonymise
// players" on a refresh): after the copy, the players in the copy's folder
// get made-up identities. One run maps every real UUID to the same new UUID
// and every name to Player1, Player2, ... (in the order the lists name them),
// so a player's data stays together. Covered:
//   - files named after a UUID: playerdata, stats and advancements of every
//     world, and plugin files and folders named after a UUID (renamed)
//   - whitelist.json, ops.json, banned-players.json, usercache.json
//     (UUIDs and names rewritten, also the "source" of a ban when it names
//     a player)
//   - banned-ips.json emptied, logs/ and crash-reports/ deleted
//
// Not covered, and said so in the UI and docs/decisions.md: what is inside
// files (player data files hold the player's UUID and, on Paper, their last
// known name; plugin data files and plugin databases hold names and UUIDs),
// block data in the worlds (signs, books, maps, owned pets) and names in
// configs (a staff list in a plugin's config).

// AnonResult is what Anonymise changed.
type AnonResult struct {
	Players  int      `json:"players"`
	Files    int      `json:"files"`
	Lists    int      `json:"lists"`
	Warnings []string `json:"warnings"`
}

// anonDirs hold one file per player, named after their UUID, in every world.
var anonDirs = []string{"playerdata", "stats", "advancements"}

// anonDelete are folders that hold names and addresses in free text.
var anonDelete = []string{LogDir, "crash-reports"}

// uuidInRe finds a dashed UUID inside a file name.
var uuidInRe = regexp.MustCompile(`(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// maxAnonSearches bounds the per-UUID searches for plugin files when the
// quick search found too many names.
const maxAnonSearches = 100

type anonymiser struct {
	ctx   context.Context
	rt    Runtime
	id    string
	uuids map[string]string // real (dashed, lower) → fake
	names map[string]string // real (lower) → PlayerN
	order int
	res   AnonResult
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return dashed(fmt.Sprintf("%x", b[:]))
}

func (a *anonymiser) uuid(u string) string {
	u = dashed(u)
	if f, ok := a.uuids[u]; ok {
		return f
	}
	f := newUUID()
	a.uuids[u] = f
	return f
}

func (a *anonymiser) name(n string) string {
	if n == "" {
		return ""
	}
	k := strings.ToLower(n)
	if f, ok := a.names[k]; ok {
		return f
	}
	a.order++
	f := fmt.Sprintf("Player%d", a.order)
	a.names[k] = f
	return f
}

// Anonymise gives the players in a stopped server's folder made-up
// identities (see above). The caller makes sure the server is stopped and
// held.
func Anonymise(ctx context.Context, rt Runtime, serverID string) (AnonResult, error) {
	a := &anonymiser{ctx: ctx, rt: rt, id: serverID, uuids: map[string]string{}, names: map[string]string{}, res: AnonResult{Warnings: []string{}}}
	// the lists first: their order numbers the players
	lists := []string{UserCache, players.FileWhitelist, players.FileOps, players.FileBanned}
	for _, f := range lists {
		if err := a.list(f); err != nil {
			return a.res, fmt.Errorf("%s: %w", f, err)
		}
	}
	if err := a.write(players.FileBannedIPs, "[]\n", true); err != nil {
		return a.res, fmt.Errorf("%s: %w", players.FileBannedIPs, err)
	}
	renamed, err := a.worldFiles()
	if err != nil {
		return a.res, err
	}
	if err := a.pluginFiles(renamed); err != nil {
		return a.res, err
	}
	for _, d := range anonDelete {
		err := rt.FileOp(ctx, serverID, fileops.OpAction, fileops.ActionParams{Action: "delete", Paths: []string{d}}, nil)
		if err != nil && !notFound(err) {
			return a.res, fmt.Errorf("delete %s: %w", d, err)
		}
	}
	a.res.Players = len(a.uuids)
	if len(a.names) > a.res.Players {
		a.res.Players = len(a.names)
	}
	return a.res, nil
}

func notFound(err error) bool {
	var fe *fileops.Error
	return errors.As(err, &fe) && fe.Code == fileops.CodeNotFound
}

// write replaces a file; onlyIfThere leaves a missing file missing.
func (a *anonymiser) write(p, content string, onlyIfThere bool) error {
	if onlyIfThere {
		text, err := readText(a.ctx, a.rt, a.id, p)
		if err != nil || text == "" {
			return err
		}
	}
	return a.rt.FileOp(a.ctx, a.id, fileops.OpWrite, fileops.WriteParams{Path: p, Content: content}, nil)
}

// list rewrites the UUIDs and names of a list file, keeping every other field.
func (a *anonymiser) list(p string) error {
	text, err := readText(a.ctx, a.rt, a.id, p)
	if err != nil || strings.TrimSpace(text) == "" {
		return err
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(text), &list); err != nil {
		a.res.Warnings = append(a.res.Warnings, p+" is not a valid list and was emptied.")
		return a.write(p, "[]\n", false)
	}
	for _, e := range list {
		if u, ok := e["uuid"].(string); ok && u != "" {
			e["uuid"] = a.uuid(u)
		}
		if n, ok := e["name"].(string); ok && n != "" {
			e["name"] = a.name(n)
		}
		// a ban's source is a player's name, "Server" or "Console"
		if src, ok := e["source"].(string); ok {
			if _, known := a.names[strings.ToLower(src)]; known {
				e["source"] = a.name(src)
			}
		}
	}
	b, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	a.res.Lists++
	return a.write(p, string(b)+"\n", false)
}

func (a *anonymiser) listDir(p string) ([]files.Entry, error) {
	var ls fileops.Listing
	err := a.rt.FileOp(a.ctx, a.id, fileops.OpList, fileops.PathParams{Path: p}, &ls)
	if notFound(err) {
		return nil, nil
	}
	return ls.Entries, err
}

// rename gives a file named after a UUID the UUID's new name.
func (a *anonymiser) rename(p string) (bool, error) {
	dir, name := path.Split(p)
	real := uuidInRe.FindString(name)
	if real == "" {
		return false, nil
	}
	to := path.Join(dir, strings.Replace(name, real, a.uuid(real), 1))
	if err := a.rt.FileOp(a.ctx, a.id, fileops.OpAction, fileops.ActionParams{Action: "rename", Path: p, To: to}, nil); err != nil {
		return false, err
	}
	a.res.Files++
	return true, nil
}

// worldFiles renames the per-player files of every world (any top-level
// folder with a playerdata, stats or advancements folder). It returns the
// folders it went through.
func (a *anonymiser) worldFiles() ([]string, error) {
	top, err := a.listDir(".")
	if err != nil {
		return nil, err
	}
	var done []string
	for _, e := range top {
		if e.Type != "dir" || strings.HasPrefix(e.Name, ".") {
			continue
		}
		for _, sub := range anonDirs {
			dir := path.Join(e.Name, sub)
			list, err := a.listDir(dir)
			if err != nil {
				return nil, err
			}
			if list == nil {
				continue
			}
			done = append(done, dir)
			for _, f := range list {
				if _, err := a.rename(path.Join(dir, f.Name)); err != nil {
					return nil, err
				}
			}
		}
	}
	return done, nil
}

// pluginFiles renames other files and folders named after a known UUID
// (plugin data such as Essentials' userdata). One search per UUID version
// (online UUIDs are version 4, offline ones version 3) finds most; when the
// search is cut off, each UUID is searched on its own, up to a bound.
func (a *anonymiser) pluginFiles(skip []string) error {
	if len(a.uuids) == 0 {
		return nil
	}
	inSkipped := func(p string) bool {
		return slices.ContainsFunc(skip, func(d string) bool { return strings.HasPrefix(p, d+"/") })
	}
	var found []files.Entry
	cut := false
	for _, q := range []string{"-4", "-3"} {
		var res fileops.SearchResult
		if err := a.rt.FileOp(a.ctx, a.id, fileops.OpSearch, fileops.SearchParams{Q: q}, &res); err != nil {
			return err
		}
		found = append(found, res.Entries...)
		cut = cut || res.Truncated
	}
	if cut {
		found = found[:0]
		n := 0
		for real := range a.uuids {
			if n++; n > maxAnonSearches {
				a.res.Warnings = append(a.res.Warnings, fmt.Sprintf("Plugin files were searched for the first %d players only.", maxAnonSearches))
				break
			}
			var res fileops.SearchResult
			if err := a.rt.FileOp(a.ctx, a.id, fileops.OpSearch, fileops.SearchParams{Q: real}, &res); err != nil {
				return err
			}
			found = append(found, res.Entries...)
		}
	}
	// deepest first, so a renamed folder does not move what is still to do
	slices.SortFunc(found, func(x, y files.Entry) int { return strings.Count(y.Path, "/") - strings.Count(x.Path, "/") })
	seen := map[string]bool{}
	for _, e := range found {
		real := strings.ToLower(uuidInRe.FindString(e.Name))
		// top-level entries are never player data (a world named by its UUID)
		if real == "" || seen[e.Path] || inSkipped(e.Path) || !strings.Contains(e.Path, "/") {
			continue
		}
		seen[e.Path] = true
		if _, known := a.uuids[real]; !known {
			continue // a UUID that is not a player (a world's, an entity's)
		}
		if _, err := a.rename(e.Path); err != nil && !notFound(err) {
			return err
		}
	}
	return nil
}
