// Command craterium is the Craterium panel: web UI, HTTP API and the endpoint
// node agents connect to.
//
// Copyright (C) 2026 the Craterium contributors. Licensed under the GNU Affero
// General Public License v3.0 only; see LICENSE.
package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/countdown"
	"github.com/Craterium/Craterium/internal/crashwatch"
	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/httpapi"
	"github.com/Craterium/Craterium/internal/localnode"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notifier"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/phpmyadmin"
	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/schedule"
	"github.com/Craterium/Craterium/internal/servermetrics"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/internal/tickwatch"
	"github.com/Craterium/Craterium/internal/updater"
	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/hostinfo"
	"github.com/Craterium/Craterium/pkg/selfupdate"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "craterium:", err)
		os.Exit(1)
	}
}

func run() error {
	// an update helper container runs the new binary in this mode (pkg/selfupdate)
	if len(os.Args) == 3 && os.Args[1] == selfupdate.HelperFlag {
		log := slog.New(slog.NewTextHandler(os.Stderr, nil))
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		return selfupdate.Helper(ctx, dockerapi.New("/var/run/docker.sock"), os.Args[2], log)
	}
	defPath, ok := os.LookupEnv(config.EnvPrefix + "_CONFIG")
	if !ok {
		defPath = "config.toml"
	}
	cfgPath := flag.String("config", defPath, "path to config.toml (env "+config.EnvPrefix+"_CONFIG)")
	check := flag.Bool("check", false, "validate the config and exit")
	printConfig := flag.Bool("print-config", false, "print the default config.toml and exit")
	health := flag.String("healthcheck", "", "probe http://<addr>/healthz and exit (for container HEALTHCHECK)")
	showVersion := flag.Bool("version", false, "print version and exit")
	dev := flag.Bool("dev", os.Getenv(config.EnvPrefix+"_DEV") == "1", "development mode: seed a test admin (dev / craterium-dev) and a local node (env "+config.EnvPrefix+"_DEV=1)")
	resetTOTP := flag.String("reset-totp", "", "turn off the authenticator app of this user (a lost phone, e.g. of the last admin) and exit")
	setPassword := flag.String("set-password", "", "set a new password for this user, read from standard input, and exit (e.g. an admin who signs in only through an identity server that is down)")
	flag.Parse()

	switch {
	case *showVersion:
		fmt.Println(version)
		return nil
	case *printConfig:
		_, err := os.Stdout.Write(config.Template)
		return err
	case *health != "":
		return healthcheck(*health)
	}

	if !*check {
		if created, err := config.WriteTemplate(*cfgPath); err != nil {
			return fmt.Errorf("write default config: %w", err)
		} else if created {
			fmt.Fprintf(os.Stderr, "craterium: wrote default config to %s\n", *cfgPath)
		}
	}
	cfg, err := config.Load(*cfgPath, os.Environ())
	if err != nil {
		return err
	}
	if *check {
		fmt.Println("config ok")
		return nil
	}
	if *dev {
		if err := prepareDev(&cfg); err != nil {
			return err
		}
	}

	log := newLogger(cfg.Log)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.OpenSQLite(ctx, filepath.Join(cfg.Data.Dir, "craterium.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if *resetTOTP != "" {
		return resetUserTOTP(ctx, st, *resetTOTP)
	}
	if *setPassword != "" {
		return setUserPassword(ctx, st, *setPassword, os.Stdin)
	}
	if *dev {
		if err := seedDev(ctx, st, log); err != nil {
			return err
		}
	}

	hub := agentlink.New(st, log, version)
	srv, err := httpapi.New(cfg, st, hub, log, version)
	if err != nil {
		return err
	}
	srv.Dev = *dev
	// notifications: sources publish on the bus, the notifier delivers
	bus := notify.NewBus(1024)
	notif := notifier.New(st, bus, log)
	notif.PublicURL = srv.PublicURL
	notif.Instance = srv.InstanceName
	srv.SetNotifier(notif, bus)
	serverWatch := notify.NewServerWatch(bus)
	nodeWatch := notify.NewNodeWatch(bus, time.Minute)
	ticks := tickwatch.New(bus) // live TPS and lag warnings; Runtime is set with the registry
	// restarts after crashes and why they happened, for servers on every node
	crashes := crashwatch.New(st, func(nodeID string) crashwatch.Runtime {
		if rt := srv.Nodes().For(nodeID); rt != nil {
			return rt
		}
		return nil
	}, bus, log.With("component", "crashwatch"))
	serverWatch.OnCrash = crashes.Crashed
	srv.SetCrashWatch(crashes)
	hub.SetListeners(nodeWatch.Changed, func(_, id string, state serverrt.State) {
		serverWatch.Observe(id, string(state))
		ticks.State(id, state)
		crashes.State(id, state)
	})
	hub.SetLineListener(ticks.Line)
	go notif.Run(ctx)
	hub.SetAPIURL(srv.CrateriumAPIURL)
	hub.SetBehindProxy(cfg.Proxy.Enabled)
	var rt *serverrt.Manager
	var gs *geyser.Service // the panel's Geyser (Bedrock players), with the local node
	geyserAPI := geyser.NewClient("Craterium/" + version + " (+https://github.com/Craterium/Craterium)")
	autostart := func() {}
	lateDocker := func() {} // Docker answered only after the start
	var dq *quota.Service   // disk quotas, made once the node registry exists
	if !cfg.LocalNode.Enabled {
		srv.SetRuntime(nil, "") // remote nodes only
	}
	if cfg.LocalNode.Enabled {
		hostinfo.DockerSocket = cfg.LocalNode.DockerSocket
		node, hello, err := localnode.Start(ctx, st, hub, log, cfg.LocalNode.Name, version, cfg.Data.Dir)
		if err != nil {
			return fmt.Errorf("local node: %w", err)
		}
		rt = serverrt.New(st, srv.API(), log, cfg.Data.Dir, hello.Java, srv.CrateriumAPIURL)
		rt.SetBehindProxy(cfg.Proxy.Enabled)
		rt.SetListener(func(id string, ev serverrt.Event) {
			switch ev.Type {
			case "state":
				serverWatch.Observe(id, string(ev.State))
				ticks.State(id, ev.State)
				crashes.State(id, ev.State)
			case "line":
				ticks.Line(id, ev.Line)
			}
		})
		gs = geyser.New(st, log, cfg.Data.Dir, hello.Java, geyserAPI, func(ctx context.Context) string {
			if kv, err := st.Settings(ctx); err == nil && kv[store.SettingInstanceName] != "" {
				return kv[store.SettingInstanceName]
			}
			return "Craterium"
		})
		// Geyser's ports stay free of plugin ports, and a busy one gets a name
		rt.SetReservedPorts(gs.Reserves)
		rt.SetMemoryReserve(cfg.LocalNode.MemoryReserveMB)
		gs.Holder = rt.PortHolder
		maxAge := time.Duration(cfg.LocalNode.ImageRefreshDays) * 24 * time.Hour
		rt.SetImageMaxAge(maxAge)
		gs.SetImageMaxAge(maxAge)
		dc := dockerapi.New(dockerapi.SocketPath(cfg.LocalNode.DockerSocket))
		detect := func(ctx context.Context) (serverrt.DockerHost, error) {
			dh, err := serverrt.DetectDockerHost(ctx, dc, cfg.Data.Dir, cfg.LocalNode.DockerDataDir, log)
			if err == nil && dh.Container != "" {
				log.Info("panel runs in a container", "container", dh.Container[:12], "host_data_dir", cmp.Or(dh.DataDir, cfg.Data.Dir), "server_network", dh.Network, "shared", dh.Shared)
			}
			return dh, err
		}
		connected := false
		if hello.Docker.Available {
			dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			dh, err := detect(dctx)
			cancel()
			if err != nil {
				log.Error("Docker is not usable", "err", err)
			} else {
				rt.SetDocker(dc, dh)
				gs.SetDocker(dc, dh)
				connected = true
			}
		}
		if !connected {
			rt.SetDockerPending()
		}
		gs.Notify = bus
		// finish restores a crash interrupted before servers are reconnected
		nodes.NewLocal(rt).Disk.Recover(log)
		servers, err := st.ServersOnNode(ctx, node.ID)
		if err != nil {
			return fmt.Errorf("local node servers: %w", err)
		}
		rt.Restore(store.Specs(servers))
		srv.SetRuntime(rt, node.ID)
		// after the proxy (below): a server behind it needs the PROXY header from the start
		start := func(servers []*store.Server) {
			// a server over its disk quota does not start (it may be
			// measured first, so this runs in the background too)
			var ok []*store.Server
			for _, v := range servers {
				if v.Autostart {
					if err := dq.CheckStart(ctx, v); err != nil {
						rt.Note(v.ID, "\x1b[31mAutostart refused:\x1b[0m %v.", err)
						log.Warn("autostart refused", "server", v.ID, "err", err)
						continue
					}
				}
				ok = append(ok, v)
			}
			rt.Autostart(ctx, store.Specs(ok))
		}
		autostart = func() {
			go start(servers)
			if connected {
				return
			}
			// Docker did not answer: after a boot it starts the panel's container
			// before its API is up. Catch up with everything that needs it.
			go func() {
				dh, ok := serverrt.WaitDocker(ctx, dc, detect, log)
				if !ok {
					return
				}
				log.Info("Docker answers now")
				servers, err := st.ServersOnNode(ctx, node.ID)
				if err != nil {
					log.Error("local node servers", "err", err)
				}
				servers = slices.DeleteFunc(servers, func(v *store.Server) bool { return v.Runtime != "docker" })
				rt.ConnectDocker(dc, dh, store.Specs(servers))
				gs.ConnectDocker(ctx, dc, dh)
				if err := localnode.Refresh(ctx, st, node.ID, version, cfg.Data.Dir); err != nil {
					log.Warn("local node info", "err", err)
				}
				lateDocker()
				start(servers)
			}()
		}
	}
	// backups and schedules run for servers on every node, local or remote
	reg := srv.Nodes()
	dq = quota.New(st, func(id string) quota.Node {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, log.With("component", "quota"))
	dq.Notify = bus
	crashes.SetCanStart(dq.CheckStart)
	dq.Interval = cfg.Quota.CheckInterval.Duration
	dq.WarnPercent = cfg.Quota.WarnPercent
	srv.SetQuota(dq)
	ticks.Runtime = reg.For
	srv.SetTicks(ticks)
	go dq.Run(ctx)
	bk := backup.New(st, func(id string) backup.Node {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, log)
	bk.Notify = bus
	bk.Quota = dq
	bk.Recover(ctx)
	srv.RecoverMigrations(ctx)
	srv.RecoverTransfers(ctx)
	go bk.RunOrphanCleanup(ctx, 6*time.Hour) // only with a grace period set in Settings
	sched := schedule.New(st, func(id string) schedule.Runtime {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, bk, log)
	sched.Notify = bus
	sched.CanStart = dq.CheckStart
	// warnings in game before restarts and stops, from the panel and from
	// schedules alike (one countdown per server)
	cd := countdown.New(st, bk, log.With("component", "countdown"))
	cd.Online = srv.OnlineCount
	cd.CanStart = dq.CheckStart
	sched.Countdown = cd
	srv.SetCountdown(cd)
	crashes.SetKeepDown(cd.StopPending)
	sched.Start(ctx)
	srv.SetBackups(bk, sched)
	// retention of personal data, player data export and erasure
	priv := privacy.New(st, func(id string) privacy.Runtime {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, log.With("component", "privacy"))
	srv.SetPrivacy(priv)
	go priv.Run(ctx)
	// timed Minecraft bans of running servers are lifted by the panel
	go srv.Players().Run(ctx, time.Minute)
	// servers other panels share with this one: their owners are polled
	go srv.RunSharing(ctx)
	upd := updater.New(st, log, version, dockerapi.SocketPath(cfg.LocalNode.DockerSocket))
	upd.SetAgents(hub)
	upd.Notify = bus
	srv.SetUpdater(upd)
	lateDocker = func() { upd.Redetect(ctx) }
	go upd.Run(ctx)
	srv.SetGeyser(gs, geyserAPI)
	if rt != nil {
		// phpMyAdmin (Settings, Database) on its own port, for local databases
		pma := phpmyadmin.New(st, log, cfg.Data.Dir, cfg.Server.Addr, srv.PanelURL, rt.Docker, srv.PhpMyAdminLogin)
		srv.SetPhpMyAdmin(pma)
		go pma.Run(ctx)
	}
	// the game proxy routes to servers on every node, local or remote
	geyserPort := 0
	if cfg.Proxy.Enabled {
		if geyserPort, err = startProxy(ctx, cfg, st, srv, bus, log); err != nil {
			return err
		}
	}
	if gs != nil {
		go gs.Run(ctx, geyserPort)
	}
	if err := startSFTP(ctx, cfg, st, srv, log); err != nil {
		return err
	}
	// per-server CPU, memory and players, after the proxy that counts players
	sm := servermetrics.New(st, reg, rt, hub.ServerUsage, srv.PlayerCount, log)
	srv.SetServerMetrics(sm)
	go sm.Run(ctx)
	autostart()
	code, err := srv.SetupCode(ctx)
	if err != nil {
		return err
	}

	go purgeSessions(ctx, st, log)

	httpSrv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	ln, err := net.Listen("tcp", cfg.Server.Addr)
	if err != nil {
		return err
	}
	log.Info("listening", "addr", ln.Addr().String(), "version", version)
	if code != "" {
		log.Info("no admin yet: open the panel in your browser to set it up", "setup_code", code)
		fmt.Fprintf(os.Stderr, "\n  ┌──────────────────────────────────────────┐\n"+
			"  │  Craterium setup code:  %-16s │\n"+
			"  │  Open the panel and enter it to begin.   │\n"+
			"  └──────────────────────────────────────────┘\n\n", code)
	}

	errc := make(chan error, 1)
	restartWith := ""
	go func() { errc <- httpSrv.Serve(ln) }()
	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		log.Info("shutting down")
	case exe := <-upd.Restart():
		restartWith = exe
		log.Info("restarting into the new version")
	}
	// an update (re-exec here, or the helper container stopping this one)
	// must not take the game servers down
	keepServers := cfg.LocalNode.KeepServersRunning || restartWith != "" || upd.Status(context.Background()).State == "restarting"
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err = httpSrv.Shutdown(shutdownCtx)
	if rt != nil {
		if keepServers {
			log.Info("leaving servers running; they are reconnected on the next start")
		} else {
			log.Info("stopping servers")
		}
		rt.Shutdown(keepServers)
	}
	if gs != nil {
		gs.Shutdown(keepServers)
	}
	if restartWith != "" {
		st.Close()
		stop()
		return selfupdate.Reexec(restartWith) // returns only if the exec failed
	}
	return err
}

func newLogger(c config.Log) *slog.Logger {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level))
	opts := &slog.HandlerOptions{Level: level}
	if c.Format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}
	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}

func purgeSessions(ctx context.Context, st *store.Store, log *slog.Logger) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if n, err := st.PurgeExpiredSessions(ctx); err != nil && ctx.Err() == nil {
			log.Warn("purge sessions", "err", err)
		} else if n > 0 {
			log.Debug("purged expired sessions", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func healthcheck(addr string) error {
	// the image's HEALTHCHECK names the default port; a panel moved to another
	// one (CRATERIUM_SERVER_ADDR) must be probed there, or it reads unhealthy
	// and an update would roll itself back
	if v := os.Getenv(config.EnvPrefix + "_SERVER_ADDR"); v != "" {
		addr = v
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	c := http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("healthz: %s", res.Status)
	}
	return nil
}
