package importer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // Crafty Controller keeps its servers in SQLite
)

// Crafty Controller 4 (https://gitlab.com/crafty-controller/crafty-4) keeps
// its database at <root>/app/config/db/crafty.sqlite (helpers.py: db_path),
// server folders at <root>/servers/<server_id> (servers_dir), and per-server
// stats in <root>/app/config/db/servers/<server_id>/crafty_server_stats.sqlite.
// Its Docker image maps app/config to ./config, so a compose folder has
// config/db/crafty.sqlite instead.

// CraftyInstall is a Crafty Controller install found on the panel host.
type CraftyInstall struct {
	Root string `json:"root"`
	// DB is the database that was read ("" when the folders were scanned instead).
	DB      string       `json:"db"`
	Servers []*Candidate `json:"servers"`
	// Error tells why the database could not be read (the folders were scanned).
	Error string `json:"error,omitempty"`
}

// craftyDBs are the places of crafty.sqlite relative to a Crafty root.
var craftyDBs = []string{"app/config/db/crafty.sqlite", "config/db/crafty.sqlite", "db/crafty.sqlite"}

// CraftyRoots are the usual install folders: the Linux installer's default,
// the Docker image's /crafty, and common hand-made ones.
func CraftyRoots() []string {
	roots := []string{
		"/crafty",
		"/var/opt/minecraft/crafty/crafty-4", "/var/opt/minecraft/crafty",
		"/opt/crafty", "/opt/crafty-4", "/opt/crafty/crafty-4", "/opt/crafty-controller",
		"/srv/crafty", "/srv/crafty-4", "/home/crafty", "/home/crafty/crafty-4",
	}
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots, filepath.Join(home, "crafty"), filepath.Join(home, "crafty-4"), filepath.Join(home, "crafty", "crafty-4"))
	}
	if m, _ := filepath.Glob("/home/*/crafty"); m != nil {
		roots = append(roots, m...)
	}
	if m, _ := filepath.Glob("/home/*/crafty/crafty-4"); m != nil {
		roots = append(roots, m...)
	}
	// Docker named volumes of a compose setup ("crafty_config", "crafty_servers")
	if m, _ := filepath.Glob("/var/lib/docker/volumes/*crafty*/_data"); m != nil {
		roots = append(roots, m...)
	}
	return roots
}

// IsCraftyRoot reports whether dir looks like a Crafty install: a database in
// one of the known places, or a servers/ folder of UUID-named server folders.
func IsCraftyRoot(dir string) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, db := range craftyDBs {
		if isFile(r, db) {
			return true
		}
	}
	return isDir(r, "app/classes") && isDir(r, "servers")
}

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// FindCrafty looks for Crafty installs in roots and one level below them.
// Folders that fail CheckSource are left out quietly.
func FindCrafty(ctx context.Context, roots []string, panelDirs []string) []*CraftyInstall {
	seen := map[string]bool{}
	var out []*CraftyInstall
	try := func(d string) {
		real, err := CheckSource(d, panelDirs)
		if err != nil || seen[real] || !IsCraftyRoot(real) {
			return
		}
		seen[real] = true
		out = append(out, ReadCrafty(ctx, real, panelDirs))
	}
	for _, d := range roots {
		if ctx.Err() != nil {
			break
		}
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			continue
		}
		try(d)
		if !seen[d] {
			if list, err := os.ReadDir(d); err == nil && len(list) < 200 {
				for _, e := range list {
					if e.IsDir() {
						try(filepath.Join(d, e.Name()))
					}
				}
			}
		}
	}
	return out
}

// craftyRow is one row of Crafty's servers table (the columns we use).
type craftyRow struct {
	ID, Name, Path, Executable, Command, Type, IP string
	Port                                          int
	running                                       bool
}

// ReadCrafty lists the servers of the Crafty install at root (already checked
// with CheckSource). The database is copied to a temporary folder first, so a
// running Crafty is never touched; if it cannot be read, the server folders
// are scanned instead.
func ReadCrafty(ctx context.Context, root string, panelDirs []string) *CraftyInstall {
	ci := &CraftyInstall{Root: root, Servers: []*Candidate{}}
	rows, db, err := readCraftyDB(ctx, root)
	if err != nil {
		ci.Error = err.Error()
	} else {
		ci.DB = db
	}
	known := map[string]bool{}
	for _, row := range rows {
		dir := craftyServerDir(root, row)
		c := &Candidate{Name: row.Name, CraftyID: row.ID, CraftyType: row.Type, CraftyRoot: root, Path: dir,
			Jars: []string{}, MaybeRunning: []string{}, Evidence: []string{}, Warnings: []string{}}
		if dir != "" {
			if real, err := CheckSource(dir, panelDirs); err != nil {
				c.Problem = err.Error()
			} else if got, err := Inspect(real); err != nil {
				c.Problem = err.Error()
			} else {
				got.Name, got.CraftyID, got.CraftyType, got.CraftyRoot = row.Name, row.ID, row.Type, root
				c = got
				known[real] = true
			}
		} else {
			c.Problem = fmt.Sprintf("The server folder %s was not found.", row.Path)
		}
		applyCrafty(c, row)
		ci.Servers = append(ci.Servers, c)
	}
	// folders in servers/ that the database does not know (or no database at all)
	if r, err := os.OpenRoot(root); err == nil {
		for _, e := range readDirNames(r, "servers") {
			if !e.IsDir() {
				continue
			}
			dir := filepath.Join(root, "servers", e.Name())
			real, err := CheckSource(dir, panelDirs)
			if err != nil || known[real] || !LooksLikeServer(real) {
				continue
			}
			if c, err := Inspect(real); err == nil {
				if uuidRe.MatchString(e.Name()) {
					c.CraftyID = e.Name()
				}
				c.CraftyRoot = root
				if ci.DB != "" {
					c.Warnings = append(c.Warnings, "Crafty's database does not list this folder.")
				}
				ci.Servers = append(ci.Servers, c)
			}
		}
		r.Close()
	}
	sort.SliceStable(ci.Servers, func(i, j int) bool { return strings.ToLower(ci.Servers[i].Name) < strings.ToLower(ci.Servers[j].Name) })
	return ci
}

// craftyServerDir maps the path Crafty stored to this host: Crafty may have
// run in Docker (/crafty/servers/<id>) or the install may be mounted somewhere
// else, so <root>/servers/<id> is tried when the stored path is not there.
func craftyServerDir(root string, row craftyRow) string {
	var tries []string
	if row.Path != "" && filepath.IsAbs(row.Path) {
		tries = append(tries, row.Path)
	}
	if base := path.Base(strings.ReplaceAll(row.Path, "\\", "/")); row.Path != "" && base != "." && base != "/" && base != ".." {
		tries = append(tries, filepath.Join(root, "servers", base))
	}
	if uuidRe.MatchString(row.ID) {
		tries = append(tries, filepath.Join(root, "servers", row.ID))
	}
	for _, t := range tries {
		if fi, err := os.Stat(t); err == nil && fi.IsDir() {
			return t
		}
	}
	return ""
}

var xmxRe = regexp.MustCompile(`-Xmx(\d+)([kKmMgG]?)\b`)

// MemoryFromCommand reads -Xmx from a Java command line, in MB (0 = none).
func MemoryFromCommand(cmd string) int {
	m := xmxRe.FindStringSubmatch(cmd)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0
	}
	switch strings.ToLower(m[2]) {
	case "g":
		return n * 1024
	case "k":
		return n / 1024
	case "":
		return n / (1024 * 1024)
	}
	return n
}

// applyCrafty adds what Crafty's database knows to a candidate.
func applyCrafty(c *Candidate, row craftyRow) {
	if row.Type != "" && row.Type != "minecraft-java" {
		c.Problem = fmt.Sprintf("Crafty runs this as %q; only Minecraft Java servers can be imported.", row.Type)
	}
	if mb := MemoryFromCommand(row.Command); mb > 0 {
		c.MemoryMB = mb
	}
	if row.Executable != "" && c.Path != "" {
		if exe, err := cleanRel(row.Executable); err == nil && !strings.Contains(exe, "/") {
			for _, j := range c.Jars {
				if j == exe {
					if c.ArgsFile == "" {
						c.Jar = exe
					}
					c.Evidence = append(c.Evidence, "Crafty starts "+exe)
				}
			}
		}
	}
	if c.Port == 0 && row.Port > 0 {
		c.Port = row.Port
	}
	if row.running {
		c.MaybeRunning = append(c.MaybeRunning, "Crafty last reported it as running")
	}
}

// readCraftyDB copies crafty.sqlite (and its WAL) to a temporary folder and
// reads the servers table there.
func readCraftyDB(ctx context.Context, root string) ([]craftyRow, string, error) {
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, "", err
	}
	defer r.Close()
	var dbRel string
	for _, d := range craftyDBs {
		if isFile(r, d) {
			dbRel = d
			break
		}
	}
	if dbRel == "" {
		return nil, "", errors.New("no crafty.sqlite found; the server folders were scanned instead")
	}
	db, tmp, err := openCopy(ctx, r, dbRel)
	if err != nil {
		return nil, "", fmt.Errorf("could not read %s (%v); the server folders were scanned instead", dbRel, err)
	}
	defer os.RemoveAll(tmp)
	defer db.Close()

	cols, err := tableColumns(ctx, db, "servers")
	if err != nil || !cols["server_id"] || !cols["server_name"] || !cols["path"] {
		return nil, "", fmt.Errorf("%s has no servers table this version understands; the server folders were scanned instead", dbRel)
	}
	want := []string{"server_id", "server_name", "path", "executable", "execution_command", "type", "server_ip", "server_port"}
	var sel []string
	for _, c := range want {
		if cols[c] {
			sel = append(sel, "COALESCE(CAST("+c+" AS TEXT), '')")
		} else {
			sel = append(sel, "''")
		}
	}
	q := "SELECT " + strings.Join(sel, ", ") + " FROM servers"
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	var out []craftyRow
	for rows.Next() {
		var row craftyRow
		var port string
		if err := rows.Scan(&row.ID, &row.Name, &row.Path, &row.Executable, &row.Command, &row.Type, &row.IP, &port); err != nil {
			return nil, "", err
		}
		row.Port, _ = strconv.Atoi(port)
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, "", err
	}
	// running flags: older Crafty 4 versions keep server_stats in the main
	// database, newer ones one stats database per server
	statsDir := path.Join(path.Dir(dbRel), "servers")
	for k := range out {
		out[k].running = craftyRunning(ctx, db, r, statsDir, out[k].ID)
	}
	return out, filepath.Join(root, filepath.FromSlash(dbRel)), nil
}

func craftyRunning(ctx context.Context, main *sql.DB, r *os.Root, statsDir, id string) bool {
	if !uuidRe.MatchString(id) {
		return false
	}
	query := func(db *sql.DB) (bool, bool) {
		cols, err := tableColumns(ctx, db, "server_stats")
		if err != nil || !cols["running"] || !cols["server_id"] {
			return false, false
		}
		order := ""
		if cols["created"] {
			order = " ORDER BY created DESC"
		}
		var running bool
		if err := db.QueryRowContext(ctx, "SELECT running FROM server_stats WHERE server_id = ?"+order+" LIMIT 1", id).Scan(&running); err != nil {
			return false, false
		}
		return running, true
	}
	if isFile(r, statsDir+"/"+id+"/crafty_server_stats.sqlite") {
		if db, tmp, err := openCopy(ctx, r, statsDir+"/"+id+"/crafty_server_stats.sqlite"); err == nil {
			running, ok := query(db)
			db.Close()
			os.RemoveAll(tmp)
			if ok {
				return running
			}
		}
	}
	running, _ := query(main)
	return running
}

func tableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		cols[n] = true
	}
	if len(cols) == 0 {
		return nil, fmt.Errorf("no table %s", table)
	}
	return cols, rows.Err()
}

// maxDBCopy bounds the copy of a Crafty database.
const maxDBCopy = 512 << 20

// openCopy copies an SQLite file (with -wal, if any) out of the source and
// opens the copy read-only. The caller removes the returned folder.
func openCopy(ctx context.Context, r *os.Root, rel string) (*sql.DB, string, error) {
	tmp, err := os.MkdirTemp("", "craterium-crafty-")
	if err != nil {
		return nil, "", err
	}
	dst := filepath.Join(tmp, "crafty.sqlite")
	if err := copyOut(r, rel, dst); err != nil {
		os.RemoveAll(tmp)
		return nil, "", err
	}
	if isFile(r, rel+"-wal") {
		if err := copyOut(r, rel+"-wal", dst+"-wal"); err != nil {
			os.RemoveAll(tmp)
			return nil, "", err
		}
	}
	// the copy is ours, so SQLite may replay the WAL into it; query_only keeps
	// this code from changing anything else
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dst)+"?_pragma=query_only(1)&_pragma=busy_timeout(2000)")
	if err != nil {
		os.RemoveAll(tmp)
		return nil, "", err
	}
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		os.RemoveAll(tmp)
		return nil, "", err
	}
	return db, tmp, nil
}

func copyOut(r *os.Root, rel, dst string) error {
	fi, err := r.Lstat(rel)
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	if fi.Size() > maxDBCopy {
		return errors.New("the database is larger than 512 MB")
	}
	in, err := r.Open(rel)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, io.LimitReader(in, maxDBCopy)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
