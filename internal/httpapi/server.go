// Package httpapi is the panel's HTTP API (/api/v1), the agent endpoint and the
// embedded web UI, routed with chi.
package httpapi

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/countdown"
	"github.com/Craterium/Craterium/internal/crashwatch"
	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notifier"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/phpmyadmin"
	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/schedule"
	"github.com/Craterium/Craterium/internal/sftpserver"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/internal/tickwatch"
	"github.com/Craterium/Craterium/internal/updater"
	"github.com/Craterium/Craterium/internal/webui"
	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type Server struct {
	cfg     config.Config
	store   *store.Store
	hub     *agentlink.Hub
	api     *craterapi.Client
	log     *slog.Logger
	version string
	ips     *clientIPs

	loginLimit   *auth.Limiter
	accountLimit *auth.Limiter
	hashSlots    chan struct{} // concurrent password checks during login
	setupLimit   *auth.Limiter
	chatLimit    *auth.Limiter // chat messages per user
	tokenLimit   *auth.Limiter // failed API token checks per address
	claimLimit   *auth.Limiter // share code claims per address (share_owner.go)
	claimGlobal  *auth.Limiter // share code claims over all addresses

	shareConns shareCancels    // open requests of shares, ended on revoke (share_owner.go)
	remotes    *remoteRegistry // servers other panels share with this one (share_remote.go)

	mu        sync.Mutex
	setupCode string

	ceremonies *ceremonyStore
	totpSetup  *pendingTOTP

	// Dev enables GET /api/v1/dev/login (one-click sign-in as the seeded dev user).
	Dev bool

	rt        *serverrt.Manager // the local node's runtime (files and backups use it directly)
	localNode string
	nodes     *nodes.Registry  // every node's runtime
	upd       *updater.Updater // nil: updates off

	proxy   ProxyState       // nil when the built-in proxy is off
	guard   *gameproxy.Guard // bot protection; nil when the proxy is off (protection.go)
	proxyLn ProxyListener
	players func(serverID string) int
	netw    *networkState // player limits and the DNS check (network.go)

	liveMetrics atomic.Pointer[LiveMetrics] // see SetServerMetrics
	promOnce    sync.Once                   // /metrics handler, built on first use
	promHandler http.Handler

	bk    *backup.Service     // nil without a local node
	sched *schedule.Scheduler // nil without a local node

	addons *addons.Client // Modrinth and Hangar
	images *addons.Images // their icons and description images, proxied

	playerSvc *players.Service // the players tab (players.go)
	profile   *profileState    // one player across servers (profile.go)
	heads     *players.Heads

	geyser    *geyser.Service // nil without a local node (bedrock.go)
	geyserAPI *geyser.Client  // GeyserMC downloads (Floodgate)
	floodgate *floodgateCache // newest Floodgate build, under mu

	sftp *sftpserver.Service // nil: SFTP is off (sftp.go)

	notifier  *notifier.Service // nil: notifications off (notifications.go)
	privacy   *privacy.Service  // nil: the privacy tools answer 503 (privacy.go)
	notifyBus *notify.Bus
	pma       *phpmyadmin.Service // nil without a local node (database.go)

	quota *quota.Service     // nil: disk quotas are not enforced (quota.go)
	ticks *tickwatch.Watch   // live TPS (tick.go)
	crash *crashwatch.Watch  // restarts after crashes, crash analysis (crash.go)
	cd    *countdown.Service // warnings before restarts and stops (countdown.go)

	uploads *uploadStore // chunked uploads (uploads.go)
	jobs    jobBoard     // progress of plugin installs (progress.go)

	sso *ssoState // single sign-on: OIDC and LDAP (sso.go)

	router http.Handler  // what Handler built; MCP tools call the API through it (mcp.go)
	mig    *migrations   // software changes (migrate.go)
	xfer   *transferJobs // clones, refreshes and moves (transfer.go)
	// onlineHook replaces the hub's view of which remote nodes are online (tests)
	onlineHook func(nodeID string) bool
}

func New(cfg config.Config, st *store.Store, hub *agentlink.Hub, log *slog.Logger, version string) (*Server, error) {
	ips, err := newClientIPs(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, err
	}
	ac := addons.New(version)
	// the node that downloads a plugin introduces itself the same way
	fileops.UserAgent = ac.UserAgent()
	s := &Server{
		cfg: cfg, store: st, hub: hub, log: log, version: version, ips: ips,
		addons:     ac,
		images:     addons.NewImages(ac.UserAgent()),
		api:        craterapi.New(version),
		loginLimit: auth.NewLimiter(10, 30*time.Second),
		// an account over all addresses: 100 tries, then one every 10 s
		accountLimit: auth.NewLimiter(100, 10*time.Second),
		hashSlots:    make(chan struct{}, 4),
		setupLimit:   auth.NewLimiter(5, time.Minute),
		chatLimit:    auth.NewLimiter(5, time.Second),
		tokenLimit:   auth.NewLimiter(20, 30*time.Second),
		claimLimit:   auth.NewLimiter(5, time.Minute),
		claimGlobal:  auth.NewLimiter(30, 10*time.Second),
		remotes:      newRemoteRegistry(),
		ceremonies:   newCeremonyStore(),
		totpSetup:    &pendingTOTP{m: map[string]pendingSecret{}},
		netw:         newNetworkState(),
		heads:        players.NewHeads(),
		uploads:      newUploadStore(cfg.Data.Dir),
		mig:          newMigrations(),
		xfer:         newTransferJobs(),
		sso:          newSSOState(),
	}
	s.playerSvc = s.newPlayers()
	s.profile = newProfileState(s) // the player profile (profile.go)
	return s, nil
}

// SetupCode creates the one-time code needed to create the first admin. It is
// printed to the log, so only someone with access to the host can claim a fresh
// instance. Returns "" when setup is already done.
func (s *Server) SetupCode(ctx context.Context) (string, error) {
	n, err := s.store.CountUsers(ctx)
	if err != nil || n > 0 {
		return "", err
	}
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	b := make([]byte, 12)
	rand.Read(b)
	var sb strings.Builder
	for i, c := range b {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(alphabet[int(c)%len(alphabet)])
	}
	s.mu.Lock()
	s.setupCode = sb.String()
	s.mu.Unlock()
	return s.setupCode, nil
}

func (s *Server) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(s.realIP)
	r.Use(s.accessLog)
	r.Use(s.recoverer)
	r.Use(securityHeaders)
	if s.Dev {
		r.Use(devLocalOnly)
	}

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok\n")) })
	r.Get("/readyz", s.readyz)
	r.Get("/metrics", s.prometheus) // 404 unless [metrics] enabled
	// resource packs for Minecraft clients (no sign-in; resourcepack.go)
	r.Get("/rp/{id}/{file}", s.serveResourcePack)

	// agents authenticate with their node token, not cookies
	r.Handle(protocol.ConnectPath, s.hub)
	r.HandleFunc(nodeapi.StreamPath, s.hub.ServeStream)

	r.Route("/api/v1", func(r chi.Router) {
		r.Use(noStore)
		r.Use(s.checkOrigin)
		r.Use(jsonOnly)
		r.Use(s.loadSession)

		r.Get("/instance", s.instance)
		// shared servers: what another panel needs to claim a share code (share_owner.go)
		r.Get("/federation/info", s.federationInfo)
		r.Post("/federation/claim", s.claimShare)
		if s.Dev {
			r.Get("/dev/login", s.devLogin)
		}

		r.Get("/setup", s.setupStatus)
		r.Post("/setup/verify", s.setupVerify)
		r.Post("/setup", s.setupCreateAdmin)

		r.Route("/auth", func(r chi.Router) {
			r.Post("/login", s.login)
			r.Post("/login/totp", s.loginTOTP)
			r.Post("/passkey/begin", s.passkeyLoginBegin)
			r.Post("/passkey/finish", s.passkeyLoginFinish)
			r.Post("/logout", s.logout)
			r.With(s.requireUser).Get("/me", s.me)
			s.ssoAuthRoutes(r) // single sign-on (sso.go)
		})

		r.Group(func(r chi.Router) {
			r.Use(s.requireUser)
			// servers another panel shares with this one are served from there (share_remote.go)
			r.Use(s.remoteServers)
			r.Use(s.serverVisible) // 404 for servers the user cannot view (access.go)

			// another panel using a share of this one (share_owner.go)
			r.Get("/federation/share", s.federationShare)
			r.Delete("/federation/share", s.leaveShare)

			r.Route("/account", func(r chi.Router) {
				r.Post("/password", s.changePassword)
				r.Get("/passkeys", s.listPasskeys)
				r.Post("/passkeys/begin", s.passkeyRegisterBegin)
				r.Post("/passkeys/finish", s.passkeyRegisterFinish)
				r.Delete("/passkeys/{id}", s.deletePasskey)
				r.Post("/totp/begin", s.totpBegin)
				r.Post("/totp/enable", s.totpEnable)
				r.Post("/totp/disable", s.totpDisable)
				r.Post("/notice/dismiss", s.dismissNotice)
				// personal API tokens (tokens.go); tokens cannot reach /account
				r.Get("/export", s.exportAccount) // the user's own data (privacy.go)
				r.Get("/tokens", s.listMyTokens)
				r.Post("/tokens", s.createToken)
				r.Delete("/tokens/{id}", s.revokeMyToken)
				s.ssoAccountRoutes(r) // linked identity server accounts (sso.go)
			})
			// MCP for AI assistants, with an API token only (mcp.go)
			r.With(requireToken).Handle("/mcp", s.mcpHandler())

			// chunked uploads; the endpoint that uses one checks the rights (uploads.go)
			r.Post("/uploads", s.startUpload)
			r.Put("/uploads/{id}", s.putUploadChunk)
			r.Delete("/uploads/{id}", s.deleteUpload)
			r.Get("/uploads/{id}", s.uploadResult)

			r.Get("/software", s.software)
			r.Get("/catalog/*", s.catalog)
			r.Get("/servers", s.listServers)
			// several servers at once; each is checked like its own endpoint (serverlist.go)
			r.Post("/servers/bulk", s.bulkServers)
			r.Get("/servers/{id}", s.getServer)
			r.Get("/servers/{id}/console", s.console)
			r.Get("/servers/{id}/chat", s.chatSocket)
			r.With(s.need(store.RightChat)).Post("/servers/{id}/chat", s.sendChat)
			r.With(s.need(store.RightConsole)).Post("/servers/{id}/logs/share", s.shareLog)
			r.Get("/servers/{id}/metrics", s.serverMetrics)
			r.Get("/servers/{id}/disk", s.getDisk)
			r.Get("/servers/{id}/tick", s.getTick)
			r.Get("/servers/{id}/transfer", s.transferStatus) // clone, refresh, move (transfer.go)
			r.Get("/servers/{id}/progress", s.getProgress)
			r.Get("/servers/{id}/crash", s.getCrash)
			r.Post("/servers/{id}/disk/refresh", s.refreshDisk)
			r.With(s.need(store.RightPower)).Post("/servers/{id}/power", s.powerServer)
			r.With(s.need(store.RightPower)).Delete("/servers/{id}/countdown", s.cancelCountdown)
			// the console without a WebSocket (consoleapi.go)
			r.Get("/servers/{id}/logs", s.recentLogs)
			r.With(s.need(store.RightConsole)).Post("/servers/{id}/command", s.postCommand)

			// per-server routes check rights with s.need / s.can (access.go): the
			// global role plus the server's grants
			// files need files.read (secret files and values: secrets.go); the
			// config tab config or files.read (files.go); Code of Conduct view
			r.With(s.need(store.RightFilesRead)).Get("/servers/{id}/files", s.listFiles)
			r.With(s.need(store.RightFilesRead)).Get("/servers/{id}/files/content", s.readFile)
			r.With(s.need(store.RightFilesRead)).Get("/servers/{id}/files/download", s.downloadFiles)
			r.With(s.need(store.RightFilesRead)).Get("/servers/{id}/files/search", s.searchFiles)
			r.Get("/servers/{id}/config", s.listConfig)
			r.Get("/servers/{id}/config/doc", s.configDoc)
			r.Get("/servers/{id}/coc", s.getCoC)
			// worlds: everyone sees them; files.read or backups downloads; changing
			// needs files.write, which operators have for worlds on native servers too
			// (worlds.go checks both)
			r.Get("/servers/{id}/worlds", s.listWorlds)
			r.Get("/servers/{id}/worlds/download", s.downloadWorld)
			r.With(s.stagedBody).Post("/servers/{id}/worlds/upload", s.uploadWorld)
			r.Post("/servers/{id}/worlds/activate", s.activateWorld)
			r.Post("/servers/{id}/worlds/reset", s.resetWorld)
			r.Post("/servers/{id}/worlds/delete", s.deleteWorld)
			// plugins and mods: everyone browses; installing, updating, toggling and
			// removing need plugins (Docker only for non-admins, like files.write)
			r.Get("/servers/{id}/addons", s.addonInfo)
			r.Get("/servers/{id}/addons/search", s.addonSearch)
			r.Get("/servers/{id}/addons/project", s.addonProject)
			r.Get("/servers/{id}/addons/versions", s.addonVersions)
			r.Get("/servers/{id}/addons/installed", s.addonInstalled)
			r.Get("/addons/image", s.images.ServeHTTP)
			r.Group(func(r chi.Router) {
				r.Use(s.need(store.RightPlugins))
				r.Post("/servers/{id}/addons/install", s.addonInstall)
				r.Post("/servers/{id}/addons/toggle", s.addonToggle)
				r.Post("/servers/{id}/addons/remove", s.addonRemove)
			})
			r.Group(func(r chi.Router) {
				r.Use(s.need(store.RightFilesWrite))
				r.Put("/servers/{id}/files/content", s.writeFile)
				r.With(s.stagedBody).Post("/servers/{id}/files/upload", s.uploadFile)
				for _, a := range []string{"mkdir", "create", "rename", "delete", "extract", "compress"} {
					r.Post("/servers/{id}/files/"+a, s.fileAction)
				}
			})
			r.With(s.need(store.RightConfig)).Put("/servers/{id}/config/doc", s.putConfigDoc)
			r.With(s.need(store.RightConfig)).Put("/servers/{id}/coc", s.putCoC)
			r.Get("/servers/{id}/resource-pack", s.getResourcePack)
			r.With(s.need(store.RightConfig), s.stagedBody).Post("/servers/{id}/resource-pack", s.uploadResourcePack)
			r.With(s.need(store.RightConfig)).Delete("/servers/{id}/resource-pack", s.deleteResourcePack)
			// SFTP login per server: the sftp right changes it; without it the
			// answer says nothing about the login (sftp.go)
			r.Get("/servers/{id}/sftp", s.getSFTP)
			r.Group(func(r chi.Router) {
				r.Use(s.need(store.RightSFTP))
				r.Put("/servers/{id}/sftp", s.putSFTP)
				r.Post("/servers/{id}/sftp/password", s.resetSFTPPassword)
				r.Put("/servers/{id}/sftp/keys", s.putSFTPKeys)
			})
			// backups and schedules: everyone sees them; the backups right takes,
			// downloads and restores backups, schedules manages schedules; only admins
			// delete backups (see docs/decisions.md)
			r.Get("/servers/{id}/backups", s.listBackups)
			r.Get("/servers/{id}/schedules", s.listSchedules)
			r.Get("/schedules/preview", s.previewCron)
			r.Group(func(r chi.Router) {
				r.Use(s.need(store.RightBackups))
				r.Post("/servers/{id}/backups", s.createBackup)
				r.With(s.stagedBody).Post("/servers/{id}/backups/upload", s.uploadBackup) // also needs files.write
				r.Put("/servers/{id}/backups/options", s.putBackupOptions)
				r.Get("/servers/{id}/backups/{backup}/download", s.downloadBackup)
				r.Post("/servers/{id}/backups/{backup}/restore", s.restoreBackup)
				r.Patch("/servers/{id}/backups/{backup}", s.updateBackup)
				// single files and folders of a backup: also files.read, and
				// secrets for downloads (backupfiles.go)
				r.Get("/servers/{id}/backups/{backup}/files", s.browseBackup)
				r.Get("/servers/{id}/backups/{backup}/files/content", s.backupFileContent)
				r.Get("/servers/{id}/backups/{backup}/files/download", s.downloadBackupFiles)
				r.Post("/servers/{id}/backups/{backup}/files/restore", s.restoreBackupFiles)
			})
			r.Group(func(r chi.Router) {
				r.Use(s.need(store.RightSchedules))
				r.Post("/servers/{id}/schedules", s.createSchedule)
				r.Patch("/servers/{id}/schedules/{schedule}", s.updateSchedule)
				r.Delete("/servers/{id}/schedules/{schedule}", s.deleteSchedule)
				r.Post("/servers/{id}/schedules/{schedule}/run", s.runSchedule)
			})
			// players: everyone reads, the players right changes (players.go)
			r.Get("/servers/{id}/players", s.getPlayers)
			r.Get("/servers/{id}/notices", s.getNotices)
			r.Get("/servers/{id}/activity", s.serverActivity)
			r.Get("/servers/{id}/players/online", s.onlinePlayers)
			r.Get("/players/{uuid}/head", s.playerHead)
			r.Get("/players/profile", s.playerProfile) // one player across visible servers (profile.go)
			r.With(s.need(store.RightPlayers)).Post("/servers/{id}/players", s.changePlayers)
			r.With(requireRole(store.RoleAdmin)).Put("/settings/player-skins", s.putPlayerSkins)
			r.Get("/nodes", s.listNodes)
			r.Get("/nodes/{id}", s.getNode)
			r.Get("/nodes/{id}/metrics", s.nodeMetrics)
			r.Get("/network", s.network)
			s.protectionRoutes(r) // bot protection (protection.go)
			r.Get("/bedrock", s.bedrockInfo)
			r.Get("/servers/{id}/bedrock", s.getServerBedrock)
			r.With(requireRole(store.RoleAdmin, store.RoleOperator)).Get("/bedrock/bedrockconnect.json", s.bedrockConnectList)
			r.Get("/events", s.events)
			// settings, or resources for RAM and CPU only; some fields stay
			// admin-only (updateServer)
			r.With(s.needAny(store.RightSettings, store.RightResources)).Patch("/servers/{id}", s.updateServer)
			// the custom limbo world (limboworld.go)
			r.Get("/servers/{id}/limbo-structure", s.getLimboStructure)
			r.With(s.need(store.RightSettings), s.stagedBody).Post("/servers/{id}/limbo-structure", s.uploadLimboStructure)
			r.With(s.need(store.RightSettings)).Delete("/servers/{id}/limbo-structure", s.deleteLimboStructure)
			s.notifyRoutes(r)
			s.databaseRoutes(r) // a server's own MariaDB, phpMyAdmin (database.go)

			r.Group(func(r chi.Router) {
				r.Use(requireRole(store.RoleAdmin))
				r.Post("/onboarding/complete", s.onboardingComplete)
				r.Get("/update", s.getUpdate)
				r.Post("/update/check", s.checkUpdate)
				r.Post("/update/apply", s.applyUpdate)
				r.Put("/update/settings", s.putUpdateSettings)
				r.Get("/settings", s.getSettings)
				r.Put("/settings", s.putSettings)
				r.Put("/settings/proxy-port", s.putProxyPort)
				r.Get("/settings/secret-files", s.getSecretFiles)
				r.Put("/settings/secret-files", s.putSecretFiles)
				r.Get("/settings/warnings", s.getWarnSettings)
				r.Put("/settings/warnings", s.putWarnSettings)
				r.Post("/settings/craterium-api/test", s.testCrateriumAPI)
				r.Get("/settings/backups", s.getBackupSettings)
				r.Put("/settings/backups", s.putBackupSettings)
				r.Post("/settings/backups/s3/test", s.testS3)
				s.orphanRoutes(r)
				r.Get("/settings/geyser", s.geyserStatus)
				r.Put("/settings/geyser", s.putGeyser)
				r.Post("/settings/geyser/update", s.updateGeyser)
				r.Post("/settings/geyser/restart", s.restartGeyser)
				r.Get("/settings/geyser/log", s.geyserLog)
				r.Get("/settings/geyser/plugins", s.geyserPlugins)
				r.Put("/servers/{id}/bedrock", s.putServerBedrock)
				r.Delete("/servers/{id}/backups/{backup}", s.deleteBackup)

				r.Post("/servers", s.createServer)
				s.importRoutes(r)
				// sharing a server with another panel (share_owner.go)
				r.Get("/servers/{id}/shares", s.listShares)
				r.Post("/servers/{id}/shares", s.createShare)
				r.Patch("/servers/{id}/shares/{share}", s.updateShare)
				r.Delete("/servers/{id}/shares/{share}", s.deleteShare)
				// servers other panels share with this one (share_remote.go)
				r.Get("/shared-servers", s.listRemoteServers)
				r.Post("/shared-servers", s.addRemoteServer)
				r.Patch("/shared-servers/{id}", s.updateRemoteServer)
				r.Delete("/shared-servers/{id}", s.deleteRemoteServer)
				r.Get("/servers/{id}/access", s.listAccess)
				r.Put("/servers/{id}/access/{user}", s.putAccess)
				r.Delete("/servers/{id}/access/{user}", s.deleteAccess)
				r.Delete("/servers/{id}", s.deleteServer)
				r.Post("/servers/{id}/reinstall", s.reinstallServer)
				// change the software or Minecraft version (migrate.go)
				r.Get("/servers/{id}/migrate", s.migrateStatus)
				r.Get("/servers/{id}/migrate/plan", s.migratePlanHandler)
				r.Post("/servers/{id}/migrate/plan", s.migratePlanHandler)
				r.Post("/servers/{id}/migrate", s.migrateApplyHandler)
				// copies, test-copy refreshes and moves (transfer.go)
				r.Post("/servers/{id}/clone", s.cloneServer)
				r.Post("/servers/{id}/refresh", s.refreshServer)
				r.Post("/servers/{id}/move", s.moveServer)
				r.Delete("/servers/{id}/copy-of", s.unlinkCopy)

				r.Post("/nodes", s.createNode)
				r.Patch("/nodes/{id}", s.renameNode)
				r.Post("/nodes/{id}/token", s.rotateNodeToken)
				r.Delete("/nodes/{id}", s.deleteNode)

				r.Get("/bans", s.listBans)
				r.Post("/bans", s.createBan)
				r.Delete("/bans/{id}", s.deleteBan)

				r.Get("/users", s.listUsers)
				r.Post("/users", s.createUser)
				r.Patch("/users/{id}", s.updateUser)
				r.Delete("/users/{id}", s.deleteUser)
				r.Post("/users/{id}/totp/reset", s.resetUserTOTP)
				r.Get("/tokens", s.listAllTokens)
				s.privacyRoutes(r) // retention, player data export and erasure (privacy.go)
				r.Delete("/tokens/{id}", s.revokeAnyToken)
				s.ssoAdminRoutes(r) // single sign-on settings and links (sso.go)
			})
		})

		r.NotFound(func(w http.ResponseWriter, r *http.Request) { problem(w, http.StatusNotFound, "No such endpoint.") })
	})

	r.Handle("/*", webui.Handler())
	s.router = r
	return r
}

// API returns the Craterium API client, shared with the server runtime.
func (s *Server) API() *craterapi.Client { return s.api }

// CrateriumAPIURL returns the Craterium API the admin configured.
func (s *Server) CrateriumAPIURL(ctx context.Context) string {
	if e, err := s.settings(ctx); err == nil && e.CrateriumAPI != "" {
		return e.CrateriumAPI
	}
	return s.cfg.CrateriumAPI.URL
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.store.Ping(ctx); err != nil {
		http.Error(w, "database unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Write([]byte("ok\n"))
}

// ---- effective settings: config wins over values saved in the panel ----

type effective struct {
	InstanceName   string
	PublicURL      string
	CrateriumAPI   string
	OnboardingDone bool
	Locked         map[string]bool
}

func (s *Server) settings(ctx context.Context) (effective, error) {
	kv, err := s.store.Settings(ctx)
	if err != nil {
		return effective{}, err
	}
	e := effective{
		InstanceName:   kv[store.SettingInstanceName],
		PublicURL:      kv[store.SettingPublicURL],
		CrateriumAPI:   kv[store.SettingCrateriumAPI],
		OnboardingDone: kv[store.SettingOnboardingDone] == "true",
		Locked:         map[string]bool{},
	}
	if e.InstanceName == "" {
		e.InstanceName = "Craterium"
	}
	if s.cfg.Server.PublicURL != "" {
		e.PublicURL = s.cfg.Server.PublicURL
		e.Locked["public_url"] = true
	}
	if e.CrateriumAPI == "" {
		e.CrateriumAPI = s.cfg.CrateriumAPI.URL
	}
	return e, nil
}

// publicURL falls back to the URL of the current request before onboarding saved one.
func (s *Server) publicURL(r *http.Request) string {
	if e, err := s.settings(r.Context()); err == nil && e.PublicURL != "" {
		return e.PublicURL
	}
	return requestOrigin(r)
}

func requestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// allowedOrigins are the browser origins that may call the API and use passkeys.
func (s *Server) allowedOrigins(r *http.Request) []string {
	out := []string{originOf(s.publicURL(r))}
	for _, o := range s.cfg.Auth.ExtraOrigins {
		out = append(out, originOf(o))
	}
	return out
}

func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return u.Scheme + "://" + u.Host
}

func (s *Server) instance(w http.ResponseWriter, r *http.Request) {
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"name":            e.InstanceName,
		"version":         s.version,
		"setup_needed":    n == 0,
		"onboarding_done": e.OnboardingDone,
		// the address passkeys are bound to; the UI warns when opened elsewhere
		"public_url": e.PublicURL,
		"dev":        s.Dev,
		// where "Share log" uploads to ("" = off), shown before uploading
		"log_share": logShareHost(s.cfg.LogShare.URL),
		"license":   "AGPL-3.0-only",
		"source":    "https://github.com/Craterium/Craterium",
	})
}

func (s *Server) internal(w http.ResponseWriter, r *http.Request, err error) {
	s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err, "request_id", middleware.GetReqID(r.Context()))
	problem(w, http.StatusInternalServerError, fmt.Sprintf("Something went wrong (request %s). Check the panel log.", middleware.GetReqID(r.Context())))
}

// devLogin signs in as the seeded dev admin. Only routed in -dev mode.
// devLocalOnly refuses every request in dev mode that does not come from this
// machine or does not name it in the Host header. Dev mode signs anyone in as
// admin with one click; without the Host check a website could reach it
// through DNS rebinding (its own name pointing at 127.0.0.1).
func devLocalOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, _, _ := net.SplitHostPort(r.RemoteAddr)
		host := r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
		host = strings.Trim(host, "[]")
		if a := net.ParseIP(ip); a == nil || !a.IsLoopback() || (host != "localhost" && !isLoopbackIP(host)) {
			http.Error(w, "dev mode only answers on localhost", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackIP(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) devLogin(w http.ResponseWriter, r *http.Request) {
	u, err := s.store.UserByUsername(r.Context(), "dev")
	if err != nil {
		problem(w, http.StatusNotFound, "No dev user. Start with an empty data dir and -dev.")
		return
	}
	if err := s.startSession(w, r, u.ID, false); err != nil {
		s.internal(w, r, err)
		return
	}
	next := r.URL.Query().Get("next")
	// a backslash counts as a slash in browsers: "/\\evil.example" leaves the site
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") {
		next = "/"
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// recoverer turns panics into a logged 500 with a JSON problem (API) or HTML page (UI).
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				s.log.Error("panic", "value", v, "path", r.URL.Path, "request_id", middleware.GetReqID(r.Context()))
				if strings.HasPrefix(r.URL.Path, "/api/") {
					problem(w, http.StatusInternalServerError, "The panel hit an error. Check the panel log.")
				} else {
					webui.ErrorPage(w, http.StatusInternalServerError, "Something broke", "The panel hit an error. Check the panel log.")
				}
			}
		}()
		next.ServeHTTP(w, r)
	})
}
