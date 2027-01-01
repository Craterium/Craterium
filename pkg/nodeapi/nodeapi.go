// Package nodeapi lists the calls and notifications between the panel and a
// node agent, on top of the transport in pkg/protocol. The agent
// (github.com/Craterium/Agent) runs the same server runtime (pkg/serverrt) as
// the panel's local node; these messages drive it remotely.
//
// Panel → agent calls (params → result):
//
//	servers.restore  Restore             → map[id]Restored  (after welcome: reconnect running servers)
//	server.install   Install             → nothing (progress comes as events)
//	server.start     ServerParams        → nothing
//	server.restart   ServerParams        → nothing
//	server.stop      IDParams            → nothing
//	server.kill      IDParams            → nothing
//	server.delete    IDParams            → nothing
//	server.command   Command             → nothing
//	server.note      Note                → nothing
//	stream.open      StreamOpen          → UploadResult for uploads, else nothing; answered when the stream is done
//	                                       (backup.store: when the archive is checked and in place)
//	files.op         FilesOp             → the operation's result (pkg/fileops; addons.* downloads and
//	                                       manages plugin and mod jars on the node, see fileops/addons.go)
//	agent.update     AgentUpdate         → AgentUpdateResult (the agent restarts after answering)
//	backup.archive   BackupArchive       → backupfs.ArchiveResult (answered when the archive is written)
//	backup.s3upload  BackupUpload        → nothing (answered when the upload is done)
//	backup.remove    BackupRemove        → nothing
//	backup.replace   BackupReplace       → BackupReplaced (the server must be stopped; held while files are swapped)
//	backup.list      nothing             → BackupList (every archive in the backups folder, for the
//	                                       orphan cleanup; agents before it answer unknown_call)
//	server.probe     Probe               → serverrt.TickStats (agents before it answer unknown_call)
//	backup.index     BackupIndex         → backupfs.IndexInfo (builds the archive's index if it has none;
//	                                       may read the whole archive once)
//	backup.browse    BackupBrowse        → backupfs.BrowseResult (a folder, a search, one entry or a
//	                                       restore plan, from the index; CodeNoIndex without one)
//	backup.restorepaths BackupRestorePaths → backupfs.RestorePathsResult (single files and folders back
//	                                       into the server folder, in place or below Into)
//	                                       The three backup.index/browse/restorepaths calls and the
//	                                       stream kinds backup.read and backup.zip exist in agents
//	                                       that announce FeatureBackupBrowse.
//
// Backups of a server are stored on its node (<data>/backups/<id>, see
// pkg/backupfs). S3 settings travel with each call that needs them; the agent
// never stores them.
//
// Agent → panel notifications:
//
//	event            Event               console line, state change, install progress
//	install.result   InstallResult       written to the panel's database
//	metrics          Metrics             node load every few seconds, with the
//	                                     usage of its running servers (Servers,
//	                                     from serverrt.Manager.SampleUsage)
//	progress         Progress            how far a long call of the panel is
//	                                     (backup.archive, backup.s3upload,
//	                                     backup.replace, backup.index,
//	                                     backup.restorepaths, files.op addons.fetch),
//	                                     at most every
//	                                     250 ms per call; agents before it send
//	                                     none and the panel shows the step only
//
// Image pulls and install downloads report through the runtime's own events
// (serverrt.Event "install" steps and "progress"), which travel as event
// notifications.
package nodeapi

import (
	"encoding/json"
	"sync"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Calls.
const (
	CallRestore = "servers.restore"
	CallInstall = "server.install"
	CallStart   = "server.start"
	CallRestart = "server.restart"
	CallStop    = "server.stop"
	CallKill    = "server.kill"
	CallDelete  = "server.delete"
	CallCommand = "server.command"
	CallNote    = "server.note"
	CallStream  = "stream.open"
	CallFiles   = "files.op"
	CallUpdate  = "agent.update"
	CallProbe   = "server.probe"

	CallBackupArchive = "backup.archive"
	CallBackupUpload  = "backup.s3upload"
	CallBackupRemove  = "backup.remove"
	CallBackupReplace = "backup.replace"
	CallBackupList    = "backup.list"

	CallBackupIndex        = "backup.index"
	CallBackupBrowse       = "backup.browse"
	CallBackupRestorePaths = "backup.restorepaths"
)

// Notifications.
const (
	NotifyEvent         = "event"
	NotifyInstallResult = "install.result"
	NotifyMetrics       = "metrics"
	NotifyProgress      = "progress"
)

// Error codes in protocol.Reply.Code, mapped back to the runtime's errors.
const (
	CodeRunning    = "running"
	CodeNotRunning = "not_running"
	CodeBusy       = "busy"
	CodeMemory     = "memory" // too little free RAM for a start
	// Probe failures (serverrt.ErrProbeUnsupported, ErrProbeBusy, ErrNoAnswer).
	CodeProbeUnsupported = "probe_unsupported"
	CodeProbeBusy        = "probe_busy"
	CodeNoAnswer         = "no_answer"
	// CodeBackupMissing: the archive is not on the node (backupfs.ErrMissing).
	CodeBackupMissing = "backup_missing"
	// CodeNoIndex: the backup has no index yet (backupfs.ErrNoIndex); the
	// panel asks for backup.index first.
	CodeNoIndex = "backup_no_index"
	// CodeNotInBackup: a path is not in the backup (backupfs.ErrNotInBackup).
	CodeNotInBackup = "backup_not_in"
	// CodeTooLarge: a file is too large for a preview (backupfs.ErrTooLarge).
	CodeTooLarge = "too_large"
)

type Restore struct {
	Servers []*serverrt.Server `json:"servers"`
	// BehindProxy: game traffic reaches the servers through the panel's proxy
	// (over a stream), so they expect a PROXY v2 header and may bind to loopback.
	BehindProxy bool `json:"behind_proxy"`
}

type ServerParams struct {
	Server *serverrt.Server `json:"server"`
}

type Install struct {
	Server     *serverrt.Server `json:"server"`
	AcceptEULA bool             `json:"accept_eula"`
	// APIURL is the Craterium API the panel uses; the agent downloads from it.
	APIURL string `json:"api_url"`
}

type IDParams struct {
	ID string `json:"id"`
}

type Command struct {
	ID   string `json:"id"`
	Line string `json:"line"`
	// Echo is shown in the console instead of the command (serverrt.Manager.CommandEcho);
	// "" or an agent from before it shows "> line".
	Echo string `json:"echo,omitempty"`
}

// Probe asks a running server for its tick stats (serverrt.Manager.Probe).
type Probe struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type Note struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

type Event struct {
	ID    string         `json:"id"`
	Event serverrt.Event `json:"event"`
	// StartedAt is set with state events: when the current process started.
	StartedAt int64 `json:"started_at,omitempty"`
	// CanCommand is set with state events: console input works.
	CanCommand bool `json:"can_command,omitempty"`
	// ProxyProtocol is set with state events: the server expects a PROXY v2 header.
	ProxyProtocol bool `json:"proxy_protocol,omitempty"`
}

// Restored is the state of one server after servers.restore.
type Restored struct {
	Snapshot      serverrt.Snapshot `json:"snapshot"`
	StartedAt     int64             `json:"started_at,omitempty"`
	CanCommand    bool              `json:"can_command"`
	ProxyProtocol bool              `json:"proxy_protocol"`
}

type InstallResult struct {
	ID        string `json:"id"`
	State     string `json:"state"` // installing, installed, failed
	Error     string `json:"error,omitempty"`
	MCVersion string `json:"mc_version,omitempty"`
	Build     string `json:"build,omitempty"`
	JavaMajor int    `json:"java_major,omitempty"`
	Launch    string `json:"launch,omitempty"`
	// OnlyState: just the state changed (SetInstallState), keep the rest
	OnlyState bool `json:"only_state,omitempty"`
}

// Metrics is one sample of the node's load.
type Metrics struct {
	At        int64   `json:"at"`
	CPU       float64 `json:"cpu"`
	MemUsed   uint64  `json:"mem_used"`
	MemTotal  uint64  `json:"mem_total"`
	DiskUsed  uint64  `json:"disk_used"`
	DiskTotal uint64  `json:"disk_total"`
	// Servers is the CPU and memory of the node's running servers, from
	// serverrt.Manager.SampleUsage. Agents before this field send none; the
	// panel then charts only their player counts.
	Servers []serverrt.Usage `json:"servers,omitempty"`
}

// Streams carry bytes that do not belong on the JSON connection: game traffic
// (one stream per player), later file transfers and backups. The panel sends
// stream.open with a one-time token; the agent opens a WebSocket to StreamPath
// with its node token and the stream token, and both sides then treat the
// WebSocket as a plain byte stream (binary messages).
const StreamPath = "/api/agent/v1/stream"

// Stream kinds.
const (
	StreamGame     = "game"     // connect to the server's game port and pass bytes both ways
	StreamUpload   = "upload"   // the panel sends a file's bytes and closes; stored at Path
	StreamDownload = "download" // the agent sends Paths (one file as is, else a zip) and closes
	// the agent sends the backup archive Path of Server and closes; the call
	// fails before the stream opens when the file is missing
	StreamBackupDownload = "backup.download"
	// StreamBackupStore: the panel sends a finished backup archive (an
	// uploaded backup, converted on the panel) of Size bytes with SHA256 and
	// closes; the agent stores it as <data>/backups/<Server>/<Path> through a
	// .partial file (backupfs.Disk.BackupReceive) and answers once it is in
	// place. It refuses before reading when the disk cannot hold it, and keeps
	// nothing unless size and checksum match. Only agents that announce
	// FeatureBackupStore know this kind.
	StreamBackupStore = "backup.store"
	// StreamSFTP carries one SFTP session (the subsystem's bytes, after the
	// panel did SSH and the login): the agent serves it with pkg/sftpd in
	// Server's folder until either side closes. Paths lists the files that
	// may not be read (sftpd.Options.NoRead). Only agents that announce
	// FeatureSFTP know this kind; older ones fail the call.
	StreamSFTP = "sftp"
	// StreamBackupRead: the agent sends one file (Paths[0]) of the backup
	// Source, at most Size bytes, and closes. StreamBackupZip: the agent
	// sends the selected Paths of the backup Source as a zip and closes.
	// Both fail the call before the stream opens when a path is not in the
	// backup or the backup has no index. Only agents that announce
	// FeatureBackupBrowse know them.
	StreamBackupRead = "backup.read"
	StreamBackupZip  = "backup.zip"
)

// Features an agent announces in protocol.AgentHello.Features, for calls and
// stream kinds added after the first agent release.
const (
	FeatureSFTP        = "sftp"         // stream kind StreamSFTP
	FeatureBackupStore = "backup.store" // stream kind StreamBackupStore
	// FeatureBackupBrowse: backup.index, backup.browse, backup.restorepaths
	// and the stream kinds StreamBackupRead and StreamBackupZip.
	FeatureBackupBrowse = "backup.browse"
)

type StreamOpen struct {
	Token  string   `json:"token"`
	Kind   string   `json:"kind"`
	Server string   `json:"server"`
	Path   string   `json:"path,omitempty"`  // upload; backup.download, backup.store: the archive's file name
	Paths  []string `json:"paths,omitempty"` // download; sftp: files that may not be read
	// backup.store: the archive's size and hex SHA-256; backup.read: the
	// largest file that may be sent
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	// Source is the backup of backup.read and backup.zip.
	Source *backupfs.Source `json:"source,omitempty"`
}

// Progress is how far a long call is. Task is the call's type; ID tells calls of one task on one server apart
// where several can run at once (FilesOp.ProgressID), else "".
type Progress struct {
	Server   string            `json:"server"`
	Task     string            `json:"task"`
	ID       string            `json:"id,omitempty"`
	Progress progress.Progress `json:"progress"`
}

// ProgressReporter returns a reporter (for progress.With) that sends a
// call's progress with notify. Reports are throttled again here, so a
// worker that reports too often cannot flood the connection, and sent from
// a goroutine of their own, latest first: a slow connection drops reports
// instead of slowing the work down.
func ProgressReporter(notify func(typ string, data any) bool, server, task, id string) progress.Func {
	var mu sync.Mutex
	var pending *Progress
	sending := false
	return progress.Throttle(func(p progress.Progress) {
		mu.Lock()
		pending = &Progress{Server: server, Task: task, ID: id, Progress: p}
		if sending {
			mu.Unlock()
			return
		}
		sending = true
		mu.Unlock()
		go func() {
			for {
				mu.Lock()
				v := pending
				pending = nil
				if v == nil {
					sending = false
					mu.Unlock()
					return
				}
				mu.Unlock()
				notify(NotifyProgress, *v)
			}
		}()
	}, progress.Every)
}

type UploadResult struct {
	Size int64 `json:"size"`
}

// FilesOp runs a pkg/fileops operation in a server's folder.
type FilesOp struct {
	Server string          `json:"server"`
	Op     string          `json:"op"`
	Params json.RawMessage `json:"params,omitempty"`
	// ProgressID: the panel wants progress notifications for this call
	// (addons.fetch), with this Progress.ID.
	ProgressID string `json:"progress_id,omitempty"`
}

// BackupArchive writes a server's folder to <data>/backups/<Server>/<File>.
type BackupArchive struct {
	Server string `json:"server"`
	backupfs.ArchiveRequest
}

// BackupUpload copies an archive to S3.
type BackupUpload struct {
	Server string            `json:"server"`
	File   string            `json:"file"`
	Target backupfs.S3Target `json:"target"`
}

// BackupRemove deletes an archive; File "" deletes every archive of Server.
type BackupRemove struct {
	Server string `json:"server"`
	File   string `json:"file,omitempty"`
}

// BackupReplace replaces a stopped server's folder with a backup.
type BackupReplace struct {
	Server string          `json:"server"`
	Source backupfs.Source `json:"source"`
}

type BackupReplaced struct {
	Warnings []string `json:"warnings"`
}

// BackupList answers backup.list: backupfs.Disk.BackupList on the node.
type BackupList struct {
	Files []backupfs.ArchiveFile `json:"files"`
}

// BackupIndex makes sure a backup has an index (backupfs.Disk.BackupIndex).
type BackupIndex struct {
	Server string          `json:"server"`
	Source backupfs.Source `json:"source"`
}

// BackupBrowse lists a backup's contents from its index.
type BackupBrowse struct {
	Server string `json:"server"`
	backupfs.BrowseRequest
}

// BackupRestorePaths restores single files and folders of a backup. With
// Stopped set the agent holds the server and refuses unless it is stopped,
// like backup.replace.
type BackupRestorePaths struct {
	Server string `json:"server"`
	backupfs.RestorePathsRequest
}

// AgentUpdate asks the agent to check for (CheckOnly) or install its newest
// release (github.com/Craterium/Agent, verified like the panel's).
type AgentUpdate struct {
	CheckOnly  bool `json:"check_only"`
	Prerelease bool `json:"prerelease"`
}

type AgentUpdateResult struct {
	Current string `json:"current"`
	Latest  string `json:"latest,omitempty"` // "" = up to date
	Mode    string `json:"mode"`
	Blocked string `json:"blocked,omitempty"`
	// Started: the update is installed (binary) or handed to the helper
	// container; the agent reconnects with the new version shortly.
	Started bool `json:"started,omitempty"`
}
