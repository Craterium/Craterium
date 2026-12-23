package httpapi

// Bedrock players: the panel's Geyser (Settings, Bedrock) and Floodgate per
// server (server Settings, "Bedrock players"). See internal/geyser and
// docs/decisions.md, "Bedrock players".

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// SetGeyser wires the panel's Geyser and the GeyserMC download API (Floodgate
// builds). Without it the Bedrock endpoints say Geyser is not available.
func (s *Server) SetGeyser(g *geyser.Service, api *geyser.Client) {
	s.geyser, s.geyserAPI = g, api
}

// Modrinth projects: Floodgate (Fabric and NeoForge builds) and Fabric API.
const (
	floodgateModrinth = "bWrNNfkb"
	fabricAPIModrinth = "P7dR8mSH"
)

// floodgatePlan says where Floodgate comes from for a server's software and
// where its key goes.
type floodgatePlan struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"`
	Label     string `json:"label,omitempty"`
	Source    string `json:"source,omitempty"` // geysermc, modrinth
	Platform  string `json:"-"`                // GeyserMC download name, or Modrinth loader
	Dir       string `json:"dir,omitempty"`    // plugins, mods
	KeyPath   string `json:"-"`
	Note      string `json:"note,omitempty"`
}

func floodgateFor(software string) floodgatePlan {
	plugin := func(platform, label string) floodgatePlan {
		return floodgatePlan{Supported: true, Label: label, Source: "geysermc", Platform: platform, Dir: "plugins", KeyPath: "plugins/floodgate/key.pem"}
	}
	mod := func(loader, label string) floodgatePlan {
		// FabricLoader.getConfigDir()/floodgate (checked in the Floodgate-Fabric jar)
		return floodgatePlan{Supported: true, Label: label, Source: "modrinth", Platform: loader, Dir: "mods", KeyPath: "config/floodgate/key.pem"}
	}
	switch strings.ToLower(software) {
	case "paper", "purpur", "pufferfish", "leaf", "leaves", "spigot":
		return plugin("spigot", "Floodgate plugin (Spigot/Paper)")
	case "folia", "canvas":
		p := plugin("spigot", "Floodgate plugin (Spigot/Paper)")
		p.Note = "Floodgate on Folia is not tested here."
		return p
	case "velocity":
		p := plugin("velocity", "Floodgate plugin (Velocity)")
		p.Note = "Turn Bedrock players on for the servers behind this proxy too: Floodgate there needs the same key."
		return p
	case "waterfall", "bungeecord":
		p := plugin("bungee", "Floodgate plugin (BungeeCord)")
		p.Note = "Turn Bedrock players on for the servers behind this proxy too: Floodgate there needs the same key."
		return p
	case "fabric", "quilt":
		p := mod("fabric", "Floodgate mod (Fabric)")
		p.Note = "Floodgate for Fabric needs Fabric API; the panel installs it from Modrinth when it is missing."
		return p
	case "neoforge":
		return mod("neoforge", "Floodgate mod (NeoForge)")
	case "vanilla":
		return floodgatePlan{Reason: "Vanilla servers cannot load Floodgate, so Bedrock players cannot join them. Use Paper, Fabric or NeoForge for Bedrock players."}
	}
	return floodgatePlan{Reason: "There is no Floodgate for " + software + ", so Bedrock players cannot join this server."}
}

// isFloodgateJar reports whether a jar in plugins/ or mods/ is Floodgate.
func isFloodgateJar(name string) bool {
	return strings.Contains(strings.ToLower(name), "floodgate")
}

type bedrockServerView struct {
	Enabled  bool          `json:"enabled"`
	Plan     floodgatePlan `json:"floodgate_plan"`
	Geyser   bool          `json:"geyser_enabled"` // Settings, Bedrock: Geyser is on
	Running  bool          `json:"geyser_running"`
	Port     int           `json:"bedrock_port"`
	Address  string        `json:"address,omitempty"` // what Bedrock players type ("" without a hostname)
	Jar      string        `json:"jar,omitempty"`     // the Floodgate jar found ("" = not installed)
	Disabled bool          `json:"jar_disabled,omitempty"`
	Latest   string        `json:"latest,omitempty"` // newest Floodgate (GeyserMC builds)
	Update   bool          `json:"update_available"`
	KeyOK    bool          `json:"key_ok"` // the server has the panel's key
	// RestartNeeded: Floodgate or its key changed after the running server started.
	RestartNeeded bool   `json:"restart_needed"`
	FabricAPI     *bool  `json:"fabric_api,omitempty"`
	Error         string `json:"error,omitempty"` // the node could not be asked
}

func (s *Server) bedrockPort(ctx context.Context) (int, bool) {
	set, err := geyser.LoadSettings(ctx, s.store)
	if err != nil {
		return 19132, false
	}
	return set.Port, set.Enabled && s.geyser != nil
}

// bedrockAddress is what a Bedrock player types for a hostname.
func bedrockAddress(host string, port int) string {
	if host == "" {
		return ""
	}
	if port != 19132 {
		return fmt.Sprintf("%s (port %d)", host, port)
	}
	return host
}

// GET /servers/{id}/bedrock (every role): Floodgate state; no secrets.
func (s *Server) getServerBedrock(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.bedrockView(r.Context(), v))
}

func (s *Server) bedrockView(ctx context.Context, v *store.Server) bedrockServerView {
	port, on := s.bedrockPort(ctx)
	out := bedrockServerView{Enabled: v.Bedrock, Plan: floodgateFor(v.Software), Geyser: on, Port: port, Address: bedrockAddress(v.Hostname, port)}
	if s.geyser != nil {
		out.Running = s.geyser.Running()
	}
	if !out.Plan.Supported || v.InstallState != store.InstallInstalled {
		return out
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		out.Error = "The server's node is not connected."
		return out
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var scan fileops.AddonScan
	if err := rt.FileOp(ctx, v.ID, fileops.OpAddonScan, fileops.AddonScanParams{Dir: out.Plan.Dir}, &scan); err != nil {
		out.Error = fileops.Classify(err).Message
		return out
	}
	st, startedAt := rt.Status(v.ID)
	running := st == serverrt.StateRunning || st == serverrt.StateStarting
	var jar *fileops.AddonJar
	fabricAPI := false
	for i, j := range scan.Jars {
		if isFloodgateJar(j.Name) && (jar == nil || j.Enabled) {
			jar = &scan.Jars[i]
		}
		if n := strings.ToLower(j.Name); strings.HasPrefix(n, "fabric-api") || strings.HasPrefix(n, "fabric_api") {
			fabricAPI = true
		}
	}
	if out.Plan.Platform == "fabric" {
		out.FabricAPI = &fabricAPI
	}
	if jar != nil {
		out.Jar, out.Disabled = jar.Name, !jar.Enabled
		if running && jar.ModTime.After(startedAt) {
			out.RestartNeeded = true
		}
		if out.Plan.Source == "geysermc" && s.geyserAPI != nil {
			if b, err := s.latestFloodgate(ctx); err == nil {
				if d, ok := b.Downloads[out.Plan.Platform]; ok {
					out.Latest = b.Label()
					out.Update = !strings.EqualFold(d.SHA256, jar.SHA256)
				}
			}
		}
	}
	key, err := geyser.FloodgateKey(ctx, s.store)
	if err == nil {
		have, err := readSmallFile(ctx, rt, v.ID, out.Plan.KeyPath)
		out.KeyOK = err == nil && subtle.ConstantTimeCompare(have, key) == 1
		if out.KeyOK && running {
			var stat fileops.StatResult
			if rt.FileOp(ctx, v.ID, fileops.OpStat, fileops.StatParams{Paths: []string{out.Plan.KeyPath}}, &stat) == nil && stat.ModTime.After(startedAt) {
				out.RestartNeeded = true
			}
		}
	}
	return out
}

// floodgateCache keeps the newest Floodgate build for a while: the server
// page asks on every view.
type floodgateCache struct {
	at    time.Time
	build geyser.Build
}

func (s *Server) latestFloodgate(ctx context.Context) (geyser.Build, error) {
	s.mu.Lock()
	c := s.floodgate
	s.mu.Unlock()
	if c != nil && time.Since(c.at) < time.Hour {
		return c.build, nil
	}
	b, err := s.geyserAPI.Latest(ctx, "floodgate")
	if err != nil {
		return b, err
	}
	s.mu.Lock()
	s.floodgate = &floodgateCache{at: time.Now(), build: b}
	s.mu.Unlock()
	return b, nil
}

// readSmallFile reads a file of at most 4 KB from a server's folder (also on
// remote nodes). The key is binary, so the text read operation cannot be used.
func readSmallFile(ctx context.Context, rt nodes.Runtime, id, path string) ([]byte, error) {
	return readFileUpTo(ctx, rt, id, path, 4096)
}

func readFileUpTo(ctx context.Context, rt nodes.Runtime, id, path string, max int) ([]byte, error) {
	var buf limitedBuffer
	buf.max = max
	if err := rt.Download(ctx, id, []string{path}, &buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type limitedBuffer struct {
	bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.max {
		return 0, errors.New("file too large")
	}
	return b.Buffer.Write(p)
}

// PUT /servers/{id}/bedrock (admin): {"enabled": true} installs or updates
// Floodgate (sha256/sha512 checked, on the server's node) and writes the
// panel's key; false only stops Bedrock players (Floodgate stays installed).
func (s *Server) putServerBedrock(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	v, rt := s.fileWriteTarget(w, r, store.RightPlugins) // admin-only route
	if rt == nil {
		return
	}
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	u := userFrom(r)
	if !in.Enabled {
		if err := s.store.SetBedrock(ctx, v.ID, false); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(ctx, u.ID, "server.bedrock", v.ID, "off")
		s.proxyChanged()
		v.Bedrock = false
		writeJSON(w, http.StatusOK, s.bedrockView(ctx, v))
		return
	}
	plan := floodgateFor(v.Software)
	if !plan.Supported {
		problem(w, http.StatusConflict, plan.Reason)
		return
	}
	if v.InstallState != store.InstallInstalled {
		problem(w, http.StatusConflict, "Install the server first.")
		return
	}
	detail, err := s.installFloodgate(ctx, v, rt, plan, u.ID)
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	key, err := geyser.FloodgateKey(ctx, s.store)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if _, err := rt.Upload(ctx, v.ID, plan.KeyPath, bytes.NewReader(key)); err != nil {
		s.fileError(w, r, err)
		return
	}
	if err := s.store.SetBedrock(ctx, v.ID, true); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(ctx, u.ID, "server.bedrock", v.ID, "on: "+detail)
	s.proxyChanged()
	v.Bedrock = true
	writeJSON(w, http.StatusOK, s.bedrockView(ctx, v))
}

// installFloodgate puts the newest Floodgate for plan into the server's
// folder (replacing an older Floodgate jar) and returns what it did.
func (s *Server) installFloodgate(ctx context.Context, v *store.Server, rt nodes.Runtime, plan floodgatePlan, userID string) (string, error) {
	var scan fileops.AddonScan
	if err := rt.FileOp(ctx, v.ID, fileops.OpAddonScan, fileops.AddonScanParams{Dir: plan.Dir}, &scan); err != nil {
		return "", err
	}
	replace := ""
	for _, j := range scan.Jars {
		if isFloodgateJar(j.Name) {
			replace = j.Name
			break
		}
	}
	var fetch fileops.AddonFetchParams
	var label string
	var record *store.AddonInstall
	switch plan.Source {
	case "geysermc":
		if s.geyserAPI == nil {
			return "", &addons.Error{Status: http.StatusServiceUnavailable, Message: "GeyserMC downloads are not available in this panel."}
		}
		b, err := s.geyserAPI.Latest(ctx, "floodgate")
		if err != nil {
			return "", &addons.Error{Status: http.StatusBadGateway, Message: err.Error()}
		}
		d, ok := b.Downloads[plan.Platform]
		if !ok {
			return "", &addons.Error{Status: http.StatusBadGateway, Message: "GeyserMC has no Floodgate " + plan.Platform + " build with a checksum."}
		}
		fetch = fileops.AddonFetchParams{Dir: plan.Dir, Name: d.Name, URL: s.geyserAPI.URL(b, plan.Platform), SHA256: d.SHA256}
		label = "Floodgate " + b.Label()
	case "modrinth":
		p := addons.For(v.Software, v.Kind, v.MCVersion)
		p.Loaders = []string{plan.Platform}
		ver, err := s.latestModrinth(ctx, p, floodgateModrinth)
		if err != nil {
			return "", err
		}
		fetch = fileops.AddonFetchParams{Dir: plan.Dir, Name: jarName(ver.File.Name, ver.ProjectID, ver.Number), URL: ver.File.URL,
			Size: ver.File.Size, SHA1: ver.File.SHA1, SHA256: ver.File.SHA256, SHA512: ver.File.SHA512}
		label = "Floodgate " + ver.Number + " (Modrinth)"
		record = &store.AddonInstall{ServerID: v.ID, Dir: plan.Dir, Source: addons.Modrinth, ProjectID: ver.ProjectID, VersionID: ver.ID, VersionName: ver.Number, InstalledBy: userID}
	}
	// an older Floodgate (or the same file) is replaced; the same file is
	// recognised by its hash and left alone
	fetch.Replace = replace
	var res fileops.AddonFetchResult
	if err := rt.FileOp(ctx, v.ID, fileops.OpAddonFetch, fetch, &res); err != nil {
		return "", err
	}
	if strings.HasSuffix(res.Name, ".disabled") {
		// Bedrock players need it loaded
		var tr fileops.AddonToggleResult
		if err := rt.FileOp(ctx, v.ID, fileops.OpAddonToggle, fileops.AddonToggleParams{Dir: plan.Dir, Name: res.Name, Enabled: true}, &tr); err != nil {
			return "", err
		}
		res.Name = tr.Name
	}
	if record != nil {
		record.File, record.SHA512, record.SHA256 = strings.TrimSuffix(res.Name, ".disabled"), res.SHA512, res.SHA256
		if fetch.Replace != "" {
			_ = s.store.DeleteAddonInstall(ctx, v.ID, plan.Dir, strings.TrimSuffix(fetch.Replace, ".disabled"))
		}
		_ = s.store.PutAddonInstall(ctx, record)
	}
	detail := label + " -> " + plan.Dir + "/" + res.Name
	if res.Already {
		detail += " (already there)"
	}
	if plan.Platform == "fabric" {
		hasAPI := false
		for _, j := range scan.Jars {
			n := strings.ToLower(j.Name)
			hasAPI = hasAPI || strings.HasPrefix(n, "fabric-api") || strings.HasPrefix(n, "fabric_api")
		}
		if !hasAPI {
			if name, err := s.installFabricAPI(ctx, v, rt, userID); err != nil {
				s.log.Warn("Fabric API for Floodgate", "server", v.ID, "err", err)
				detail += "; Fabric API missing (" + err.Error() + ")"
			} else {
				detail += "; Fabric API -> mods/" + name
			}
		}
	}
	return detail, nil
}

func (s *Server) latestModrinth(ctx context.Context, p addons.Platform, project string) (*addons.Version, error) {
	list, err := s.addons.Versions(ctx, p, addons.Modrinth, project, false)
	if err != nil {
		return nil, err
	}
	ver := addons.Latest(list)
	if ver == nil || ver.File == nil || ver.File.URL == "" {
		return nil, &addons.Error{Status: http.StatusConflict, Message: "Modrinth has no version for " + strings.Join(p.Loaders, ", ") + " " + p.GameVersion + " yet."}
	}
	return ver, nil
}

func (s *Server) installFabricAPI(ctx context.Context, v *store.Server, rt nodes.Runtime, userID string) (string, error) {
	p := addons.For(v.Software, v.Kind, v.MCVersion)
	ver, err := s.latestModrinth(ctx, p, fabricAPIModrinth)
	if err != nil {
		return "", err
	}
	var res fileops.AddonFetchResult
	if err := rt.FileOp(ctx, v.ID, fileops.OpAddonFetch, fileops.AddonFetchParams{Dir: "mods", Name: jarName(ver.File.Name, ver.ProjectID, ver.Number), URL: ver.File.URL,
		Size: ver.File.Size, SHA1: ver.File.SHA1, SHA256: ver.File.SHA256, SHA512: ver.File.SHA512}, &res); err != nil {
		return "", err
	}
	_ = s.store.PutAddonInstall(ctx, &store.AddonInstall{ServerID: v.ID, Dir: "mods", File: res.Name, Source: addons.Modrinth, ProjectID: ver.ProjectID,
		VersionID: ver.ID, VersionName: ver.Number, SHA512: res.SHA512, SHA256: res.SHA256, InstalledBy: userID})
	return res.Name, nil
}

// ---- Geyser (Settings, Bedrock): admin only ----

func (s *Server) geyserStatus(w http.ResponseWriter, r *http.Request) {
	if s.geyser == nil {
		problem(w, http.StatusNotFound, "Geyser needs the panel's local node (local_node.enabled = true).")
		return
	}
	st, err := s.geyser.Status(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) putGeyser(w http.ResponseWriter, r *http.Request) {
	if s.geyser == nil {
		problem(w, http.StatusNotFound, "Geyser needs the panel's local node (local_node.enabled = true).")
		return
	}
	cur, err := geyser.LoadSettings(r.Context(), s.store)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	in := cur
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if in.Enabled && s.proxy == nil {
		problem(w, http.StatusConflict, "Geyser connects to the built-in proxy, which is off (proxy.enabled = false).")
		return
	}
	if in.Enabled && (in.Port != cur.Port || in.MediaPort() != cur.MediaPort() || !cur.Enabled) {
		// a port another program holds would only show in Geyser's log
		if msg := s.geyserPortsBusy(r.Context(), in, cur); msg != "" {
			problem(w, http.StatusConflict, msg)
			return
		}
	}
	if err := geyser.SaveSettings(r.Context(), s.store, in); err != nil {
		s.internal(w, r, err)
		return
	}
	detail := fmt.Sprintf("enabled=%t port=%d transport=%s webrtc_port=%d memory_mb=%d", in.Enabled, in.Port, in.Transport, in.MediaPort(), in.MemoryMB)
	s.store.Audit(r.Context(), userFrom(r).ID, "geyser.settings", "geyser", detail)
	s.geyser.Apply()
	s.geyserStatus(w, r)
}

// geyserPortsBusy says which of the Bedrock ports something else has, or "".
// cur are the settings Geyser runs with now: the ports it holds itself do not
// count. A server's extra ports count also while it is stopped.
func (s *Server) geyserPortsBusy(ctx context.Context, set, cur geyser.Settings) string {
	list, err := s.store.Servers(ctx)
	if err != nil {
		return "Could not check the servers' ports: " + err.Error()
	}
	for _, v := range list {
		if !s.nodes.IsLocal(v.NodeID) {
			continue
		}
		for _, p := range set.Ports() {
			if v.Port == p.Port && p.Protocol == "tcp" {
				return fmt.Sprintf("Port %d is the game port of %s.", p.Port, v.Name)
			}
			for _, x := range v.ExtraPorts {
				if x.Port == p.Port && x.Protocol == p.Protocol {
					return fmt.Sprintf("Port %d/%s is an extra port of %s. Remove it there (Settings, Extra ports) and restart that server, or pick another Bedrock port.", p.Port, p.Protocol, v.Name)
				}
			}
		}
	}
	var mine *geyser.Settings
	if cur.Enabled && s.geyser.Active() {
		mine = &cur
	}
	if c := s.geyser.CheckPorts(ctx, set, mine); len(c) > 0 {
		return c[0].Text + " " + c[0].Fix
	}
	return ""
}

func (s *Server) updateGeyser(w http.ResponseWriter, r *http.Request) {
	if s.geyser == nil {
		problem(w, http.StatusNotFound, "Geyser is not available.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Minute)
	defer cancel()
	b, err := s.geyser.Update(ctx)
	if err != nil {
		problem(w, http.StatusBadGateway, capitalize(err.Error())+".")
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "geyser.update", "geyser", b.Label())
	s.geyserStatus(w, r)
}

func (s *Server) restartGeyser(w http.ResponseWriter, r *http.Request) {
	if s.geyser == nil {
		problem(w, http.StatusNotFound, "Geyser is not available.")
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "geyser.restart", "geyser", "")
	go s.geyser.Restart(context.Background())
	s.geyserStatus(w, r)
}

func (s *Server) geyserLog(w http.ResponseWriter, r *http.Request) {
	if s.geyser == nil {
		problem(w, http.StatusNotFound, "Geyser is not available.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"lines": s.geyser.Log(500)})
}

// ---- GET /bedrock (every role): the Bedrock endpoint for the Network page ----

type bedrockInfo struct {
	Available bool   `json:"available"` // the panel can run Geyser (local node)
	Enabled   bool   `json:"enabled"`
	State     string `json:"state"`
	Port      int    `json:"port"`
	MediaPort int    `json:"media_port"`
	Transport string `json:"transport"`
	// Host is the panel's public host name, for an example address.
	Host string `json:"host,omitempty"`
}

func (s *Server) bedrockInfo(w http.ResponseWriter, r *http.Request) {
	set, err := geyser.LoadSettings(r.Context(), s.store)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := bedrockInfo{Available: s.geyser != nil, Enabled: set.Enabled, State: "disabled", Port: set.Port, MediaPort: set.MediaPort(), Transport: set.Transport}
	if s.geyser != nil {
		if st, err := s.geyser.Status(r.Context()); err == nil {
			out.State = st.State
		}
	}
	if u, err := url.Parse(s.publicURL(r)); err == nil {
		out.Host = u.Hostname()
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- GET /bedrock/bedrockconnect.json (admins and operators) ----

// bcServer is one entry of BedrockConnect's custom_servers file (see
// BedrockConnect's CustomServerHandler: name, iconUrl, address, port; iconUrl
// is optional).
type bcServer struct {
	Name    string `json:"name"`
	IconURL string `json:"iconUrl,omitempty"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

// bedrockConnectList exports the servers that take Bedrock players as a
// BedrockConnect custom_servers file. Only servers with a hostname are
// listed (BedrockConnect transfers to that name, which the proxy routes by).
// The icon is only given when the panel's public URL is public https, since
// consoles load it themselves.
func (s *Server) bedrockConnectList(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := s.store.Servers(ctx)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	set, err := geyser.LoadSettings(ctx, s.store)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	e, _ := s.settings(ctx)
	out := []bcServer{}
	for _, v := range s.visibleServers(r, list) {
		if !v.Bedrock || v.Hostname == "" {
			continue
		}
		out = append(out, bcServer{Name: v.Name, Address: v.Hostname, Port: set.Port, IconURL: publicIconURL(e.PublicURL)})
	}
	w.Header().Set("Content-Disposition", `attachment; filename="craterium-bedrockconnect.json"`)
	writeJSON(w, http.StatusOK, out)
}

// publicIconURL is the panel's icon for BedrockConnect, or "" when the panel
// URL is not a public https address (a console could not load it).
func publicIconURL(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ""
	}
	h := u.Hostname()
	if h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".internal") {
		return ""
	}
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) {
		return ""
	}
	return strings.TrimSuffix(u.String(), "/") + "/icon-192.png"
}

// BedrockStatus answers Geyser's server list pings: the MOTD from Settings,
// Bedrock (or the panel's name), and the players and limits of the servers
// that take Bedrock players.
func (s *Server) BedrockStatus() (string, int, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	motd := "Craterium"
	if e, err := s.settings(ctx); err == nil {
		motd = e.InstanceName
	}
	if set, err := geyser.LoadSettings(ctx, s.store); err == nil && set.MOTD != "" {
		motd = set.MOTD
	}
	// people type &a; Bedrock clients understand §a
	motd = ampCodeRe.ReplaceAllStringFunc(motd, func(m string) string { return "§" + strings.ToLower(m[1:]) })
	online, max := 0, 0
	if list, err := s.store.Servers(ctx); err == nil {
		for _, v := range list {
			if !v.Bedrock {
				continue
			}
			if s.players != nil {
				online += s.players(v.ID)
			}
			if m := s.netw.limits.peek(v.ID); m > 0 {
				max += m
			}
		}
	}
	if max < online {
		max = online
	}
	if max == 0 {
		max = 20
	}
	return motd, online, max
}

var (
	_         io.Writer = (*limitedBuffer)(nil)
	ampCodeRe           = regexp.MustCompile(`&[0-9a-fk-orA-FK-OR]`)
)
