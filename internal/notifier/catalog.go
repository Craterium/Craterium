// Package notifier delivers the events of internal/notify: it looks up names,
// coalesces bursts, routes each event to the channels whose rules match, and
// sends them in the background with retries (in-panel inbox, Discord, ntfy,
// a generic webhook, email over SMTP).
package notifier

import (
	"strings"

	"github.com/Craterium/Craterium/internal/notify"
)

// EventInfo describes one event type for the settings UI and for routing.
type EventInfo struct {
	Type     string          `json:"type"`
	Label    string          `json:"label"`
	Group    string          `json:"group"`
	Severity notify.Severity `json:"severity"`
	// Default: on for new channels.
	Default bool `json:"default"`
	// Server: the event belongs to a server, so a channel's server filter applies.
	Server bool `json:"server"`
	// AdminOnly: only admins see it in the panel inbox.
	AdminOnly bool `json:"admin_only"`

	title string // {server}, {node}, {subject}
}

// Catalog lists every deliverable event type, in the order the UI shows them.
var Catalog = []EventInfo{
	{Type: notify.ServerCrashed, Label: "Server crashed", Group: "Servers", Severity: notify.Error, Default: true, Server: true, title: "{server} crashed"},
	{Type: notify.ServerStartFailed, Label: "Server failed to start", Group: "Servers", Severity: notify.Error, Default: true, Server: true, title: "{server} failed to start"},
	{Type: notify.ServerStoppedUnexpectedly, Label: "Server stopped unexpectedly", Group: "Servers", Severity: notify.Warning, Default: true, Server: true, title: "{server} stopped unexpectedly"},
	{Type: notify.ServerCrashLoop, Label: "Gave up restarting after crashes", Group: "Servers", Severity: notify.Error, Default: true, Server: true, title: "{server} stays down after crashing"},
	{Type: notify.ServerInstallFailed, Label: "Install failed", Group: "Servers", Severity: notify.Error, Default: true, Server: true, title: "{server}: install failed"},
	{Type: notify.ServerStarted, Label: "Server started", Group: "Servers", Severity: notify.Success, Server: true, title: "{server} started"},
	{Type: notify.ServerStopped, Label: "Server stopped", Group: "Servers", Severity: notify.Info, Server: true, title: "{server} stopped"},
	{Type: notify.ServerDiskWarning, Label: "Disk quota almost used", Group: "Servers", Severity: notify.Warning, Default: true, Server: true, title: "{server} is close to its disk quota"},
	{Type: notify.ServerDiskOver, Label: "Disk quota exceeded", Group: "Servers", Severity: notify.Error, Default: true, Server: true, title: "{server} is over its disk quota"},
	{Type: notify.ServerLagging, Label: "Server keeps lagging", Group: "Servers", Severity: notify.Warning, Default: true, Server: true, title: "{server} can't keep up"},
	{Type: notify.BackupFailed, Label: "Backup failed", Group: "Backups and schedules", Severity: notify.Error, Default: true, Server: true, title: "Backup of {server} failed"},
	{Type: notify.BackupDone, Label: "Backup done", Group: "Backups and schedules", Severity: notify.Success, Server: true, title: "Backup of {server} done"},
	{Type: notify.CopyDone, Label: "Copy or move done", Group: "Backups and schedules", Severity: notify.Success, Server: true, title: "{subject}: {server} done"},
	{Type: notify.CopyFailed, Label: "Copy or move failed", Group: "Backups and schedules", Severity: notify.Error, Default: true, Server: true, title: "{subject}: {server} failed"},
	{Type: notify.ScheduleFailed, Label: "Schedule failed", Group: "Backups and schedules", Severity: notify.Error, Default: true, Server: true, title: "Schedule failed on {server}"},
	{Type: notify.NodeOffline, Label: "Node went offline", Group: "Nodes", Severity: notify.Error, Default: true, title: "Node {node} is offline"},
	{Type: notify.NodeOnline, Label: "Node came back", Group: "Nodes", Severity: notify.Success, Default: true, title: "Node {node} is back online"},
	{Type: notify.NodeDiskLow, Label: "Disk almost full", Group: "Nodes", Severity: notify.Warning, Default: true, title: "Disk almost full on {node}"},
	{Type: notify.UpdateAvailable, Label: "Update available", Group: "Panel", Severity: notify.Info, Default: true, AdminOnly: true, title: "Update available: {subject}"},
	{Type: notify.GeyserFailed, Label: "Geyser failed", Group: "Panel", Severity: notify.Error, Default: true, AdminOnly: true, title: "Geyser (Bedrock players) failed"},
	{Type: notify.SecurityFailedLogins, Label: "Many failed sign-ins", Group: "Security", Severity: notify.Warning, Default: true, AdminOnly: true, title: "Many failed sign-ins"},
	{Type: notify.SecurityNewLocation, Label: "Sign-in from a new address", Group: "Security", Severity: notify.Warning, Default: true, AdminOnly: true, title: "{subject} signed in from a new address"},
	{Type: notify.PlayerJoined, Label: "Player joined", Group: "Players", Severity: notify.Info, Server: true, title: "{subject} joined {server}"},
	{Type: notify.PlayerLeft, Label: "Player left", Group: "Players", Severity: notify.Info, Server: true, title: "{subject} left {server}"},
	{Type: notify.ProxyUnderAttack, Label: "Under attack mode on", Group: "Network", Severity: notify.Warning, Default: true, title: "Only known players can join now"},
	{Type: notify.ProxyAttackOver, Label: "Under attack mode off", Group: "Network", Severity: notify.Success, Default: true, title: "Everyone can join again"},
}

var testInfo = EventInfo{Type: notify.Test, Label: "Test", Severity: notify.Info, title: "Test notification"}

// Info returns the catalog entry of a type.
func Info(typ string) (EventInfo, bool) {
	if typ == notify.Test {
		return testInfo, true
	}
	for _, e := range Catalog {
		if e.Type == typ {
			return e, true
		}
	}
	return EventInfo{}, false
}

// DefaultEvents are the types a new channel starts with.
func DefaultEvents() []string {
	var out []string
	for _, e := range Catalog {
		if e.Default {
			out = append(out, e.Type)
		}
	}
	return out
}

func (e EventInfo) render(server, node, subject string) string {
	return strings.NewReplacer("{server}", orDash(server), "{node}", orDash(node), "{subject}", orDash(subject)).Replace(e.title)
}

func orDash(s string) string {
	if s == "" {
		return "?"
	}
	return s
}
