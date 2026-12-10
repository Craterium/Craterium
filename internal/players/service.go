package players

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Runtime is what the service needs from a node (nodes.Runtime has it).
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func())
	CanCommand(id string) bool
	Command(id, line string) error
	Held(id string) string
	FileOp(ctx context.Context, serverID, op string, params, out any) error
}

// Service reads and changes the players of servers on every node.
type Service struct {
	st     *store.Store
	nodes  func(nodeID string) Runtime
	log    *slog.Logger
	Mojang *MojangAPI
	Xbox   *XboxAPI // Bedrock gamertags (bedrock.go)
	// online is the built-in proxy's list (nil when the proxy is off)
	online func(serverID string) []gameproxy.OnlinePlayer

	// ReplyWait bounds how long a command's console answer is waited for.
	ReplyWait time.Duration
	// ListTTL is how long a "list" answer is reused (several viewers poll).
	ListTTL time.Duration

	mu    sync.Mutex
	lists map[string]*listCache
}

type listCache struct {
	at   time.Time
	res  OnlineList
	done chan struct{} // closed when res is filled
}

func New(st *store.Store, nodes func(nodeID string) Runtime, log *slog.Logger) *Service {
	return &Service{
		st: st, nodes: nodes, log: log, Mojang: NewMojangAPI(), Xbox: NewXboxAPI(),
		ReplyWait: 3 * time.Second, ListTTL: 10 * time.Second,
		lists: map[string]*listCache{},
	}
}

// SetProxy wires the built-in proxy's online list.
func (s *Service) SetProxy(online func(serverID string) []gameproxy.OnlinePlayer) { s.online = online }

// Error is a failure the user can act on; Status is the HTTP status.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

func userErr(status int, format string, a ...any) error {
	msg := fmt.Sprintf(format, a...)
	return &Error{Status: status, Message: strings.ToUpper(msg[:1]) + msg[1:]}
}

const (
	statusBadRequest  = 400
	statusConflict    = 409
	statusUnprocessed = 422
	statusBadGateway  = 502
)

func (s *Service) runtime(v *store.Server) (Runtime, error) {
	rt := s.nodes(v.NodeID)
	if rt == nil {
		return nil, userErr(statusConflict, "this server's node has no runtime. Turn on the local node or connect the node's agent")
	}
	return rt, nil
}

// ---- reading files ----

type textFile struct {
	content string
	sha     string
	exists  bool
}

func readFile(ctx context.Context, rt Runtime, id, path string) (textFile, error) {
	var tf fileops.TextFile
	err := rt.FileOp(ctx, id, fileops.OpRead, fileops.PathParams{Path: path}, &tf)
	var fe *fileops.Error
	if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
		return textFile{sha: fileops.Hash("")}, nil
	}
	if err != nil {
		return textFile{}, err
	}
	return textFile{content: tf.Content, sha: tf.SHA256, exists: true}, nil
}

func writeFile(ctx context.Context, rt Runtime, id, path string, base textFile, content string) error {
	return rt.FileOp(ctx, id, fileops.OpWrite, fileops.WriteParams{Path: path, Content: content, BaseSHA256: base.sha}, nil)
}

// Properties are the server.properties keys the players tab uses.
type Properties struct {
	Whitelist  bool `json:"whitelist"`
	Enforce    bool `json:"enforce_whitelist"`
	OnlineMode bool `json:"online_mode"`
	OpLevel    int  `json:"op_permission_level"`
	MaxPlayers int  `json:"max_players"`
}

func parseProperties(content string) Properties {
	p := Properties{OnlineMode: true, OpLevel: 4, MaxPlayers: 20}
	for _, e := range configedit.ParseProperties([]byte(content)) {
		v := strings.TrimSpace(e.Value)
		switch e.Key {
		case "white-list":
			p.Whitelist = strings.EqualFold(v, "true")
		case "enforce-whitelist":
			p.Enforce = strings.EqualFold(v, "true")
		case "online-mode":
			p.OnlineMode = !strings.EqualFold(v, "false")
		case "op-permission-level":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 4 {
				p.OpLevel = n
			}
		case "max-players":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				p.MaxPlayers = n
			}
		}
	}
	return p
}

// UUID modes: how the server identifies players.
const (
	ModeOnline  = "online"  // Mojang accounts
	ModeOffline = "offline" // OfflinePlayer:<name>
	ModeProxy   = "proxy"   // offline-mode behind Velocity or BungeeCord forwarding: the proxy's (online) UUIDs
)

// uuidMode reads the server's mode. Behind a forwarding proxy, online-mode is
// false in server.properties but players keep their Mojang UUIDs.
func uuidMode(ctx context.Context, rt Runtime, id string, props Properties) string {
	if props.OnlineMode {
		return ModeOnline
	}
	if f, err := readFile(ctx, rt, id, "config/paper-global.yml"); err == nil && f.exists {
		var doc struct {
			Proxies struct {
				Velocity struct {
					Enabled    bool `yaml:"enabled"`
					OnlineMode bool `yaml:"online-mode"`
				} `yaml:"velocity"`
			} `yaml:"proxies"`
		}
		if yaml.Unmarshal([]byte(f.content), &doc) == nil && doc.Proxies.Velocity.Enabled && doc.Proxies.Velocity.OnlineMode {
			return ModeProxy
		}
	}
	if f, err := readFile(ctx, rt, id, "spigot.yml"); err == nil && f.exists {
		var doc struct {
			Settings struct {
				Bungeecord bool `yaml:"bungeecord"`
			} `yaml:"settings"`
		}
		if yaml.Unmarshal([]byte(f.content), &doc) == nil && doc.Settings.Bungeecord {
			return ModeProxy
		}
	}
	return ModeOffline
}

// ---- overview ----

type Player struct {
	Name string `json:"name"`
	UUID string `json:"uuid"`
}

type Op struct {
	Player
	Level               int  `json:"level"`
	BypassesPlayerLimit bool `json:"bypasses_player_limit"`
}

type Ban struct {
	Player
	Reason  string     `json:"reason"`
	Source  string     `json:"source"`
	Created *time.Time `json:"created"`
	Expires *time.Time `json:"expires"`
	// LiftedByPanel: the server has a permanent ban and the panel lifts it at Expires
	LiftedByPanel bool `json:"lifted_by_panel"`
}

type IPBan struct {
	IP            string     `json:"ip"`
	Reason        string     `json:"reason"`
	Source        string     `json:"source"`
	Created       *time.Time `json:"created"`
	Expires       *time.Time `json:"expires"`
	LiftedByPanel bool       `json:"lifted_by_panel"`
}

// Overview is the players tab: lists, whitelist state and how changes apply.
type Overview struct {
	Supported bool           `json:"supported"` // false for proxies (Velocity has no such files)
	State     serverrt.State `json:"state"`
	// Apply is how a change takes effect now: "console" (running), "file"
	// (stopped) or "" (starting, stopping, installing, busy: wait).
	Apply      string     `json:"apply"`
	ApplyNote  string     `json:"apply_note,omitempty"`
	UUIDMode   string     `json:"uuid_mode"`
	Properties Properties `json:"properties"`
	Whitelist  []Player   `json:"whitelist"`
	Ops        []Op       `json:"ops"`
	Bans       []Ban      `json:"bans"`
	IPBans     []IPBan    `json:"ip_bans"` // nil when hidden from the caller
	IPBanCount int        `json:"ip_ban_count"`
	// Problems are files that could not be read (shown, not fatal).
	Problems []string `json:"problems"`
}

// applyMode decides whether a change goes to the console or the files.
func applyMode(rt Runtime, id string) (string, string) {
	if held := rt.Held(id); held != "" {
		return "", "The server is busy: " + held + "."
	}
	st, _ := rt.Status(id)
	switch st {
	case serverrt.StateRunning:
		if !rt.CanCommand(id) {
			return "", "The panel cannot send console commands to this server (it was reconnected on Windows). Stop it to edit the lists."
		}
		return "console", ""
	case serverrt.StateStopped, serverrt.StateCrashed, serverrt.StateFailed:
		return "file", ""
	case serverrt.StateUnknown:
		return "", "The node is offline."
	case serverrt.StateInstalling:
		return "", "The server is installing."
	}
	return "", "The server is " + string(st) + ". Wait until it is running or stopped."
}

// Overview reads the lists. withIPs: include the addresses of IP bans.
func (s *Service) Overview(ctx context.Context, v *store.Server, withIPs bool) (*Overview, error) {
	rt, err := s.runtime(v)
	if err != nil {
		return nil, err
	}
	st, _ := rt.Status(v.ID)
	o := &Overview{State: st, Whitelist: []Player{}, Ops: []Op{}, Bans: []Ban{}, Problems: []string{}}
	if v.Kind == "proxy" {
		return o, nil
	}
	o.Supported = true
	o.Apply, o.ApplyNote = applyMode(rt, v.ID)

	props, err := readFile(ctx, rt, v.ID, FileProperties)
	if err != nil {
		return nil, err
	}
	o.Properties = parseProperties(props.content)
	o.UUIDMode = uuidMode(ctx, rt, v.ID, o.Properties)

	expiry, err := s.st.BanExpiries(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	problem := func(file string, err error) {
		o.Problems = append(o.Problems, file+": "+fileops.Classify(err).Message)
	}
	o.Whitelist, o.Ops, o.Bans = readLists(ctx, rt, v.ID, expiry, problem)

	if f, err := readFile(ctx, rt, v.ID, FileBannedIPs); err != nil {
		problem(FileBannedIPs, err)
	} else if list, err := ParseList[IPBanEntry](f.content); err != nil {
		problem(FileBannedIPs, err)
	} else {
		o.IPBanCount = len(list)
		if withIPs {
			o.IPBans = []IPBan{}
			for _, e := range list {
				b := IPBan{IP: e.IP, Reason: e.Reason, Source: e.Source, Created: ParseBanTime(e.Created), Expires: ParseBanTime(e.Expires)}
				if c, err := ParseIP(e.IP); err == nil {
					if at, ok := expiry[[2]string{store.BanKindIP, c}]; ok && b.Expires == nil {
						b.Expires, b.LiftedByPanel = &at, true
					}
				}
				o.IPBans = append(o.IPBans, b)
			}
		}
	}
	return o, nil
}

// readLists reads the whitelist, operators and bans of server id; a file
// that cannot be read goes to problem and its list stays empty.
func readLists(ctx context.Context, rt Runtime, id string, expiry map[[2]string]time.Time, problem func(file string, err error)) (wl []Player, ops []Op, bans []Ban) {
	wl, ops, bans = []Player{}, []Op{}, []Ban{}
	if f, err := readFile(ctx, rt, id, FileWhitelist); err != nil {
		problem(FileWhitelist, err)
	} else if list, err := ParseList[WhitelistEntry](f.content); err != nil {
		problem(FileWhitelist, err)
	} else {
		for _, e := range list {
			wl = append(wl, Player{Name: e.Name, UUID: e.UUID})
		}
	}
	if f, err := readFile(ctx, rt, id, FileOps); err != nil {
		problem(FileOps, err)
	} else if list, err := ParseList[OpEntry](f.content); err != nil {
		problem(FileOps, err)
	} else {
		for _, e := range list {
			ops = append(ops, Op{Player: Player{Name: e.Name, UUID: e.UUID}, Level: e.Level, BypassesPlayerLimit: e.BypassesPlayerLimit})
		}
	}
	if f, err := readFile(ctx, rt, id, FileBanned); err != nil {
		problem(FileBanned, err)
	} else if list, err := ParseList[BanEntry](f.content); err != nil {
		problem(FileBanned, err)
	} else {
		for _, e := range list {
			b := Ban{Player: Player{Name: e.Name, UUID: e.UUID}, Reason: e.Reason, Source: e.Source, Created: ParseBanTime(e.Created), Expires: ParseBanTime(e.Expires)}
			if at, ok := expiry[[2]string{store.BanKindPlayer, strings.ToLower(e.Name)}]; ok && b.Expires == nil {
				b.Expires, b.LiftedByPanel = &at, true
			}
			bans = append(bans, b)
		}
	}
	return wl, ops, bans
}

// ---- online list ----

type OnlinePlayer struct {
	Name  string     `json:"name"`
	UUID  string     `json:"uuid"`
	Since *time.Time `json:"since"`
}

// OnlineList says who is online and where the panel learned it.
type OnlineList struct {
	// Source: "proxy" (the built-in proxy saw them log in), "console" (the
	// answer to "list"), "none" (not available; Note says why)
	Source  string         `json:"source"`
	Players []OnlinePlayer `json:"players"`
	Max     int            `json:"max,omitempty"`
	// Count is how many the server said are online (names it lists may be
	// dropped when they are not valid names).
	Count int       `json:"count"`
	Note  string    `json:"note,omitempty"`
	At    time.Time `json:"at"`
}

// Online lists who is online on v.
func (s *Service) Online(ctx context.Context, v *store.Server) (OnlineList, error) {
	rt, err := s.runtime(v)
	if err != nil {
		return OnlineList{}, err
	}
	st, _ := rt.Status(v.ID)
	up := st == serverrt.StateRunning || st == serverrt.StateStopping
	if s.online != nil {
		out := OnlineList{Source: "proxy", Players: []OnlinePlayer{}, At: time.Now().UTC()}
		if !up {
			return out, nil
		}
		list := s.online(v.ID)
		offline := false
		if len(list) > 0 && v.Kind != "proxy" {
			// offline-mode servers do not use the UUID the client sent
			if f, err := readFile(ctx, rt, v.ID, FileProperties); err == nil {
				props := parseProperties(f.content)
				offline = uuidMode(ctx, rt, v.ID, props) == ModeOffline
			}
		}
		for _, p := range list {
			since := p.Since
			op := OnlinePlayer{Name: p.Name, UUID: p.UUID, Since: &since}
			if offline && ValidName(p.Name) {
				op.UUID = OfflineUUID(p.Name)
			}
			out.Players = append(out.Players, op)
		}
		out.Count = len(out.Players)
		return out, nil
	}
	if v.Kind == "proxy" {
		return OnlineList{Source: "none", Players: []OnlinePlayer{}, Note: "The online list needs the panel's built-in proxy for Velocity servers.", At: time.Now().UTC()}, nil
	}
	if st != serverrt.StateRunning {
		return OnlineList{Source: "console", Players: []OnlinePlayer{}, At: time.Now().UTC()}, nil
	}
	if !rt.CanCommand(v.ID) {
		return OnlineList{Source: "none", Players: []OnlinePlayer{}, Note: "Not available: the panel cannot send console commands to this server and the built-in proxy is off.", At: time.Now().UTC()}, nil
	}
	return s.consoleList(ctx, rt, v), nil
}

// consoleList runs "list" and reads the answer, at most once per ListTTL per
// server however many people watch the tab.
func (s *Service) consoleList(ctx context.Context, rt Runtime, v *store.Server) OnlineList {
	s.mu.Lock()
	c := s.lists[v.ID]
	if c != nil && (time.Since(c.at) < s.ListTTL || !isClosed(c.done)) {
		s.mu.Unlock()
		select {
		case <-c.done:
			return c.res
		case <-ctx.Done():
			return OnlineList{Source: "none", Players: []OnlinePlayer{}, Note: "Cancelled.", At: time.Now().UTC()}
		}
	}
	c = &listCache{at: time.Now(), done: make(chan struct{})}
	s.lists[v.ID] = c
	s.mu.Unlock()

	res := OnlineList{Source: "console", Players: []OnlinePlayer{}, At: time.Now().UTC()}
	lines, err := s.command(rt, v.ID, "list", func(line string, seen []string) bool {
		if r, ok := ParseListLine(line); ok {
			return !r.NeedNames
		}
		// 1.12 and older: the names follow on the next line
		return len(seen) > 0 && isListHead(seen[len(seen)-1])
	})
	switch {
	case err != nil:
		res.Source, res.Note = "none", "The console did not take the list command: "+err.Error()+"."
	default:
		found := false
		for i, l := range lines {
			r, ok := ParseListLine(l)
			if !ok {
				continue
			}
			found = true
			res.Max, res.Count = r.Max, r.Count
			names := r.Names
			if r.NeedNames && i+1 < len(lines) {
				names = ParseNames(lines[i+1])
			}
			for _, n := range names {
				res.Players = append(res.Players, OnlinePlayer{Name: n})
			}
			break
		}
		if !found {
			res.Source, res.Note = "none", "The server did not answer the list command in time."
		}
	}
	c.res = res
	close(c.done)
	return res
}

func isListHead(l string) bool { r, ok := ParseListLine(l); return ok && r.NeedNames }

func isClosed(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// command sends one console command and collects the console lines that
// follow until done says the answer is complete or ReplyWait passes. Lines
// are cleaned (no ANSI, no log prefix); chat lines are skipped.
func (s *Service) command(rt Runtime, id, line string, done func(line string, seen []string) bool) ([]string, error) {
	_, events, cancel := rt.Subscribe(id)
	defer cancel()
	if err := rt.Command(id, line); err != nil {
		return nil, err
	}
	timeout := time.NewTimer(s.ReplyWait)
	defer timeout.Stop()
	var seen []string
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				return seen, nil
			}
			if ev.Type != "line" {
				continue
			}
			l := CleanLine(ev.Line)
			if l == "" || strings.HasPrefix(l, "<") || strings.HasPrefix(l, ">") {
				continue
			}
			seen = append(seen, l)
			if done(l, seen[:len(seen)-1]) {
				return seen, nil
			}
		case <-timeout.C:
			return seen, nil
		}
	}
}

// ---- changes ----

// Change is one edit from the players tab.
type Change struct {
	Action string // whitelist.add, whitelist.remove, whitelist.toggle, op.add, op.remove, ban.add, ban.remove, ipban.add, ipban.remove, kick
	Name   string
	IP     string
	Reason string
	// op.add: level 1 to 4 (0 = the server's op-permission-level)
	Level  int
	Bypass bool
	// ban.add, ipban.add: nil = permanent
	Expires *time.Time
	// whitelist.toggle
	Enabled *bool
	Enforce *bool
	// By is the user, for the expiry record
	By string
}

// Result says how the change was applied.
type Result struct {
	Via   string `json:"via"`   // console or file
	Reply string `json:"reply"` // the server's answer to the command, if any
	// Name is the player as resolved (Mojang's spelling for online-mode servers)
	Name string `json:"name,omitempty"`
	UUID string `json:"uuid,omitempty"`
}

// Validate checks a change's values before anything happens.
func (c *Change) Validate(now time.Time) error {
	switch c.Action {
	case "whitelist.add", "whitelist.remove":
		// Bedrock players have Floodgate's prefix; Apply checks it
		c.Name = strings.TrimSpace(c.Name)
		if !ValidName(c.Name) && !bedrockNameRe.MatchString(c.Name) {
			return &Error{Status: statusUnprocessed, Message: "Player names are 3 to 16 letters, digits or underscores. Bedrock players: Floodgate's prefix and the gamertag, like .Steve_Builder."}
		}
	case "op.add", "op.remove", "ban.add", "ban.remove", "kick":
		c.Name = strings.TrimSpace(c.Name)
		if !ValidName(c.Name) {
			return &Error{Status: statusUnprocessed, Message: "Player names are 3 to 16 letters, digits or underscores."}
		}
	case "ipban.add", "ipban.remove":
		ip, err := ParseIP(c.IP)
		if err != nil {
			return &Error{Status: statusUnprocessed, Message: "That is not an IP address (IPv4 or IPv6, no ranges)."}
		}
		c.IP = ip
	case "whitelist.toggle":
		if c.Enabled == nil && c.Enforce == nil {
			return &Error{Status: statusUnprocessed, Message: "Nothing to change."}
		}
	default:
		return &Error{Status: statusBadRequest, Message: "Unknown action."}
	}
	r, err := CleanReason(c.Reason)
	if err != nil {
		return userErr(statusUnprocessed, "%s", err.Error())
	}
	c.Reason = r
	if c.Action == "op.add" && (c.Level < 0 || c.Level > 4) {
		return &Error{Status: statusUnprocessed, Message: "Operator levels are 1 to 4."}
	}
	if c.Expires != nil {
		if c.Action != "ban.add" && c.Action != "ipban.add" {
			return &Error{Status: statusUnprocessed, Message: "Only bans expire."}
		}
		if !c.Expires.After(now) {
			return &Error{Status: statusUnprocessed, Message: "The expiry must be in the future."}
		}
		if c.Expires.After(now.AddDate(100, 0, 0)) {
			return &Error{Status: statusUnprocessed, Message: "Leave the expiry empty for a permanent ban."}
		}
		t := c.Expires.UTC().Truncate(time.Second)
		c.Expires = &t
	}
	return nil
}

// Apply validates and applies a change: by console command while the server
// runs, by editing its files while it is stopped.
func (s *Service) Apply(ctx context.Context, v *store.Server, c Change) (Result, error) {
	if err := c.Validate(time.Now()); err != nil {
		return Result{}, err
	}
	if v.Kind == "proxy" {
		return Result{}, &Error{Status: statusConflict, Message: "Velocity has no whitelist, operators or bans of its own. Manage them on the servers behind it."}
	}
	rt, err := s.runtime(v)
	if err != nil {
		return Result{}, err
	}
	mode, why := applyMode(rt, v.ID)
	if c.Action == "kick" {
		if mode != "console" {
			if st, _ := rt.Status(v.ID); st != serverrt.StateRunning {
				why = "The server is not running."
			}
			return Result{}, &Error{Status: statusConflict, Message: why}
		}
	}
	if mode != "" && (c.Action == "whitelist.add" || c.Action == "whitelist.remove") {
		tag, bedrock, err := bedrockTarget(ctx, rt, v, c.Name)
		if err != nil {
			return Result{}, err
		}
		if bedrock {
			return s.applyBedrockWhitelist(ctx, rt, v, c, mode, tag)
		}
	}
	switch mode {
	case "console":
		return s.applyConsole(ctx, rt, v, c)
	case "file":
		return s.applyFile(ctx, rt, v, c)
	}
	return Result{}, &Error{Status: statusConflict, Message: why}
}

func (s *Service) applyConsole(ctx context.Context, rt Runtime, v *store.Server, c Change) (Result, error) {
	props, err := readFile(ctx, rt, v.ID, FileProperties)
	if err != nil {
		return Result{}, err
	}
	p := parseProperties(props.content)
	var cmds []string
	add := func(cmd string, err error) error {
		if err != nil {
			return userErr(statusUnprocessed, "%s", err.Error())
		}
		cmds = append(cmds, cmd)
		return nil
	}
	switch c.Action {
	case "whitelist.add":
		err = add(WhitelistAddCmd(c.Name))
	case "whitelist.remove":
		err = add(WhitelistRemoveCmd(c.Name))
	case "whitelist.toggle":
		if c.Enforce != nil && *c.Enforce != p.Enforce {
			return Result{}, &Error{Status: statusConflict, Message: "Enforcing the whitelist can only be changed while the server is stopped (there is no command for it)."}
		}
		if c.Enabled != nil {
			cmds = append(cmds, WhitelistToggleCmd(*c.Enabled))
		}
	case "op.add":
		if (c.Level != 0 && c.Level != p.OpLevel) || c.Bypass {
			return Result{}, &Error{Status: statusConflict, Message: fmt.Sprintf("While the server runs, new operators get the server's op-permission-level (%d) without bypassing the player limit. Stop the server to choose another level.", p.OpLevel)}
		}
		err = add(OpCmd(c.Name))
	case "op.remove":
		err = add(DeopCmd(c.Name))
	case "ban.add":
		err = add(BanCmd(c.Name, c.Reason))
	case "ban.remove":
		err = add(PardonCmd(c.Name))
	case "ipban.add":
		err = add(BanIPCmd(c.IP, c.Reason))
	case "ipban.remove":
		err = add(PardonIPCmd(c.IP))
	case "kick":
		err = add(KickCmd(c.Name, c.Reason))
	}
	if err != nil {
		return Result{}, err
	}
	res := Result{Via: "console", Name: c.Name}
	for _, cmd := range cmds {
		lines, err := s.command(rt, v.ID, cmd, func(string, []string) bool { return true })
		if err != nil {
			return res, userErr(statusConflict, "the console did not take the command: %v", err)
		}
		if len(lines) > 0 {
			res.Reply = lines[0]
		}
	}
	// timed bans: the server's ban is permanent, the panel lifts it when due
	switch c.Action {
	case "ban.add", "ipban.add", "ban.remove", "ipban.remove":
		kind, target := banKey(c)
		if c.Expires != nil {
			err = s.st.SetBanExpiry(ctx, v.ID, kind, target, *c.Expires, c.By)
		} else {
			err = s.st.DeleteBanExpiry(ctx, v.ID, kind, target)
		}
		if err != nil {
			return res, err
		}
	}
	return res, nil
}

func banKey(c Change) (string, string) {
	if strings.HasPrefix(c.Action, "ipban.") {
		return store.BanKindIP, c.IP
	}
	return store.BanKindPlayer, c.Name
}

// resolve finds the UUID the stopped server will know the player by.
func (s *Service) resolve(ctx context.Context, rt Runtime, v *store.Server, p Properties, name string) (string, string, error) {
	switch uuidMode(ctx, rt, v.ID, p) {
	case ModeOffline:
		return name, OfflineUUID(name), nil
	}
	n, id, err := s.Mojang.Lookup(ctx, name)
	if errors.Is(err, ErrUnknownPlayer) {
		return "", "", userErr(statusUnprocessed, "there is no Minecraft account named %s (this server is in online mode)", name)
	}
	if err != nil {
		return "", "", userErr(statusBadGateway, "could not look up the UUID of %s: %v. Start the server and add the player then (the server looks the name up itself), or try again", name, err)
	}
	return n, id, nil
}

// editList reads a list file, lets fn change it and writes it back, refusing
// if the file changed in between.
func editList[T any](ctx context.Context, rt Runtime, id, path string, fn func([]T) ([]T, bool, error)) error {
	f, err := readFile(ctx, rt, id, path)
	if err != nil {
		return err
	}
	list, err := ParseList[T](f.content)
	if err != nil {
		return userErr(statusUnprocessed, "%s: %v. Fix it in the file manager first", path, err)
	}
	list, changed, err := fn(list)
	if err != nil || !changed {
		return err
	}
	return writeFile(ctx, rt, id, path, f, EncodeList(list))
}

func (s *Service) applyFile(ctx context.Context, rt Runtime, v *store.Server, c Change) (Result, error) {
	props, err := readFile(ctx, rt, v.ID, FileProperties)
	if err != nil {
		return Result{}, err
	}
	p := parseProperties(props.content)
	res := Result{Via: "file", Name: c.Name}
	notFound := func(what string) error {
		return userErr(statusUnprocessed, "%s is not %s", c.Name, what)
	}
	switch c.Action {
	case "whitelist.add":
		if res.Name, res.UUID, err = s.resolve(ctx, rt, v, p, c.Name); err != nil {
			return res, err
		}
		err = editList(ctx, rt, v.ID, FileWhitelist, func(l []WhitelistEntry) ([]WhitelistEntry, bool, error) {
			l, ok := AddWhitelist(l, WhitelistEntry{UUID: res.UUID, Name: res.Name})
			if !ok {
				res.Reply = res.Name + " is already on the whitelist."
			}
			return l, ok, nil
		})
	case "whitelist.remove":
		err = editList(ctx, rt, v.ID, FileWhitelist, func(l []WhitelistEntry) ([]WhitelistEntry, bool, error) {
			l, ok := RemoveWhitelist(l, c.Name)
			if !ok {
				return l, false, notFound("on the whitelist")
			}
			return l, true, nil
		})
	case "whitelist.toggle":
		set := map[string]string{}
		if c.Enabled != nil {
			set["white-list"] = strconv.FormatBool(*c.Enabled)
		}
		if c.Enforce != nil {
			set["enforce-whitelist"] = strconv.FormatBool(*c.Enforce)
		}
		if !props.exists {
			return res, &Error{Status: statusConflict, Message: "The server has no server.properties yet. Start it once first."}
		}
		err = writeFile(ctx, rt, v.ID, FileProperties, props, string(configedit.SetProperties([]byte(props.content), set)))
	case "op.add":
		level := c.Level
		if level == 0 {
			level = max(p.OpLevel, 1)
		}
		// an existing op only changes level: no lookup needed
		err = editList(ctx, rt, v.ID, FileOps, func(l []OpEntry) ([]OpEntry, bool, error) {
			for _, x := range l {
				if sameName(x.Name, c.Name) {
					res.Name, res.UUID = x.Name, x.UUID
					l, ok := SetOp(l, OpEntry{UUID: x.UUID, Name: x.Name, Level: level, BypassesPlayerLimit: c.Bypass})
					return l, ok, nil
				}
			}
			var err error
			if res.Name, res.UUID, err = s.resolve(ctx, rt, v, p, c.Name); err != nil {
				return l, false, err
			}
			l, ok := SetOp(l, OpEntry{UUID: res.UUID, Name: res.Name, Level: level, BypassesPlayerLimit: c.Bypass})
			return l, ok, nil
		})
	case "op.remove":
		err = editList(ctx, rt, v.ID, FileOps, func(l []OpEntry) ([]OpEntry, bool, error) {
			l, ok := RemoveOp(l, c.Name)
			if !ok {
				return l, false, notFound("an operator")
			}
			return l, true, nil
		})
	case "ban.add":
		if res.Name, res.UUID, err = s.resolve(ctx, rt, v, p, c.Name); err != nil {
			return res, err
		}
		created, exp := BanTimes(time.Now(), c.Expires)
		reason := c.Reason
		if reason == "" {
			reason = "Banned by an operator."
		}
		err = editList(ctx, rt, v.ID, FileBanned, func(l []BanEntry) ([]BanEntry, bool, error) {
			return SetBan(l, BanEntry{UUID: res.UUID, Name: res.Name, Created: created, Source: Source, Expires: exp, Reason: reason}), true, nil
		})
	case "ban.remove":
		err = editList(ctx, rt, v.ID, FileBanned, func(l []BanEntry) ([]BanEntry, bool, error) {
			l, ok := RemoveBan(l, c.Name)
			if !ok {
				return l, false, notFound("banned")
			}
			return l, true, nil
		})
	case "ipban.add":
		created, exp := BanTimes(time.Now(), c.Expires)
		reason := c.Reason
		if reason == "" {
			reason = "Banned by an operator."
		}
		err = editList(ctx, rt, v.ID, FileBannedIPs, func(l []IPBanEntry) ([]IPBanEntry, bool, error) {
			return SetIPBan(l, IPBanEntry{IP: c.IP, Created: created, Source: Source, Expires: exp, Reason: reason}), true, nil
		})
	case "ipban.remove":
		err = editList(ctx, rt, v.ID, FileBannedIPs, func(l []IPBanEntry) ([]IPBanEntry, bool, error) {
			l, ok := RemoveIPBan(l, c.IP)
			if !ok {
				return l, false, userErr(statusUnprocessed, "%s is not banned", c.IP)
			}
			return l, true, nil
		})
	}
	if err != nil {
		return res, err
	}
	// the file carries the expiry itself: no panel record needed
	switch c.Action {
	case "ban.add", "ban.remove", "ipban.add", "ipban.remove":
		kind, target := banKey(c)
		if err := s.st.DeleteBanExpiry(ctx, v.ID, kind, target); err != nil {
			return res, err
		}
	}
	return res, nil
}

// ---- timed bans ----

// Run lifts due timed bans every interval until ctx ends.
func (s *Service) Run(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s.LiftExpired(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// LiftExpired pardons the due bans the panel tracks. A server that is
// starting, stopping or on an offline node is tried again next time.
func (s *Service) LiftExpired(ctx context.Context) {
	due, err := s.st.DueBanExpiries(ctx, time.Now())
	if err != nil {
		s.log.Warn("timed bans", "err", err)
		return
	}
	for _, b := range due {
		v, err := s.st.Server(ctx, b.ServerID)
		if err != nil {
			continue
		}
		rt := s.nodes(v.NodeID)
		if rt == nil {
			continue
		}
		c := Change{Action: "ban.remove", Name: b.Target}
		if b.Kind == store.BanKindIP {
			c = Change{Action: "ipban.remove", IP: b.Target}
		}
		if c.Validate(time.Now()) != nil {
			_ = s.st.DeleteBanExpiry(ctx, b.ServerID, b.Kind, b.Target)
			continue
		}
		var res Result
		switch mode, _ := applyMode(rt, v.ID); mode {
		case "console":
			res, err = s.applyConsole(ctx, rt, v, c)
		case "file":
			res, err = s.applyFile(ctx, rt, v, c)
			var ue *Error
			if errors.As(err, &ue) && ue.Status == statusUnprocessed {
				err = nil // already lifted by hand
			}
		default:
			continue
		}
		if err != nil {
			s.log.Warn("lift timed ban", "server", v.ID, "target", b.Target, "err", err)
			continue
		}
		_ = s.st.DeleteBanExpiry(ctx, b.ServerID, b.Kind, b.Target)
		s.st.Audit(ctx, "", "server.players."+c.Action, v.ID, "expired: "+b.Target+" via "+res.Via)
	}
}
