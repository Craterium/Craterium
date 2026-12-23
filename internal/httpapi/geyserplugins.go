package httpapi

// Geyser installed on a server as a plugin or mod. The panel's own Geyser
// already serves every server, and a second one wants the same port.

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// geyserJarRe matches Geyser's own builds (Geyser-Spigot.jar, also
// "Geyser-Spigot(6).jar"), not add-ons such as GeyserUpdater.
var geyserJarRe = regexp.MustCompile(`(?i)^geyser([-_ ]?(spigot|paper|folia|fabric|neoforge|velocity|bungee(cord)?|viaproxy|standalone)\b.*|[-_ ]?[\d(].*)?\.jar$`)

type geyserPlugin struct {
	ServerID   string `json:"server_id"`
	ServerName string `json:"server_name"`
	File       string `json:"file"` // plugins/Geyser-Spigot.jar
	Port       int    `json:"port"` // its Bedrock port
	// Conflict: on the panel's host and on a port the panel's Geyser uses.
	Conflict bool `json:"conflict"`
}

// geyserDirs are where a server's software keeps the jar and Geyser's config.
func geyserDirs(software string) (dir string, configs []string) {
	switch strings.ToLower(software) {
	case "fabric", "quilt":
		return "mods", []string{"config/Geyser-Fabric/config.yml"}
	case "neoforge":
		return "mods", []string{"config/Geyser-NeoForge/config.yml"}
	case "velocity":
		return "plugins", []string{"plugins/Geyser-Velocity/config.yml", "plugins/geyser/config.yml"}
	case "waterfall", "bungeecord":
		return "plugins", []string{"plugins/Geyser-BungeeCord/config.yml"}
	case "vanilla", "forge":
		return "", nil
	}
	return "plugins", []string{"plugins/Geyser-Spigot/config.yml"}
}

// geyserPluginOf looks for an enabled Geyser jar on v; nil when it has none
// or its node cannot be asked.
func (s *Server) geyserPluginOf(ctx context.Context, v *store.Server, set geyser.Settings) *geyserPlugin {
	dir, configs := geyserDirs(v.Software)
	rt := s.nodes.For(v.NodeID)
	if dir == "" || rt == nil || v.InstallState != store.InstallInstalled {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var list fileops.Listing
	if err := rt.FileOp(ctx, v.ID, fileops.OpList, fileops.PathParams{Path: dir}, &list); err != nil {
		return nil
	}
	for _, e := range list.Entries {
		if e.Type == "dir" || !geyserJarRe.MatchString(e.Name) {
			continue
		}
		p := &geyserPlugin{ServerID: v.ID, ServerName: v.Name, File: dir + "/" + e.Name, Port: 19132}
		for _, c := range configs {
			if b, err := readFileUpTo(ctx, rt, v.ID, c, 256<<10); err == nil {
				p.Port = geyserConfigPort(b, v.Port)
				break
			}
		}
		p.Conflict = set.Enabled && s.nodes.IsLocal(v.NodeID) &&
			slices.ContainsFunc(set.Ports(), func(h geyser.HostPort) bool { return h.Port == p.Port })
		return p
	}
	return nil
}

// geyserConfigPort reads the Bedrock port from a Geyser config.yml.
func geyserConfigPort(b []byte, serverPort int) int {
	var c struct {
		Bedrock struct {
			Port  int  `yaml:"port"`
			Clone bool `yaml:"clone-remote-port"`
		} `yaml:"bedrock"`
	}
	_ = yaml.Unmarshal(b, &c)
	switch {
	case c.Bedrock.Clone:
		return serverPort
	case c.Bedrock.Port > 0:
		return c.Bedrock.Port
	}
	return 19132
}

// GET /settings/geyser/plugins (admin): servers with their own Geyser.
func (s *Server) geyserPlugins(w http.ResponseWriter, r *http.Request) {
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
	found := make([]*geyserPlugin, len(list))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, v := range list {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			found[i] = s.geyserPluginOf(ctx, v, set)
		})
	}
	wg.Wait()
	out := []*geyserPlugin{}
	for _, p := range found {
		if p != nil {
			out = append(out, p)
		}
	}
	writeJSON(w, http.StatusOK, out)
}
