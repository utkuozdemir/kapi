package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	_ "time/tzdata"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/pflag"
	"golang.org/x/sync/errgroup"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/admin"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/ctl"
	"github.com/utkuozdemir/kapi/internal/demo"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

var shutdownTimeout = 45 * time.Second // shorter in tests

const (
	startupRefreshTimeout  = 10 * time.Second
	modelRefreshInterval   = time.Minute
	modelDiscoveryInterval = 5 * time.Second // until every upstream has answered once
	modelRefreshTimeout    = 15 * time.Second
	handlerExitTimeout     = 5 * time.Second
	readHeaderTimeout      = 30 * time.Second
	idleTimeout            = 120 * time.Second
	adminReadTimeout       = 30 * time.Second
	adminWriteTimeout      = 30 * time.Second
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(buildVersion()) //nolint:forbidigo // version subcommand prints to stdout.

		return
	}
	if len(os.Args) > 1 && os.Args[1] == "ctl" {
		os.Exit(ctl.Run(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "config" {
		os.Exit(runConfigCommand(os.Args[2:], os.Stdout, os.Stderr))
	}

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "kapi: %v\n", err)
		os.Exit(1)
	}
}

func newServerFlagSet(name string, configFiles *[]string) *pflag.FlagSet {
	flags := pflag.NewFlagSet(name, pflag.ContinueOnError)
	flags.StringArrayVar(configFiles, "config", nil, "YAML config file path (repeatable)")
	flags.String("proxy-listen", ":8080", "Address for inference proxy listener")
	flags.String("trusted-proxy-listen", "", "Optional address for trusted-header inference proxy listener")
	flags.String(
		"trusted-header",
		"",
		"HTTP header carrying the authenticated client identity on --trusted-proxy-listen",
	)
	flags.String("admin-listen", "127.0.0.1:9090", "Address for admin UI and Prometheus /metrics listener")
	flags.String("state-file", "state.yaml", "Path to persistent runtime state file")

	return flags
}

func runConfigCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "print" {
		fmt.Fprintln(stderr, "usage: kapi config print [server flags]")

		return 2
	}

	return runConfigPrint(args[1:], stdout, stderr)
}

func runConfigPrint(args []string, stdout, stderr io.Writer) int {
	var configFiles []string
	flags := newServerFlagSet("kapi config print", &configFiles)
	flags.SetOutput(stderr)

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0
		}

		return 2
	}

	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "kapi config print: unexpected arguments: %s\n", strings.Join(flags.Args(), " "))

		return 2
	}

	cfg, err := config.Load(configFiles, flags)
	if err != nil {
		fmt.Fprintf(stderr, "kapi config print: %v\n", err)

		return 1
	}

	summary := admin.BuildConfigSummary(&cfg, &cfg)
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(summary); err != nil {
		fmt.Fprintf(stderr, "kapi config print: %v\n", err)

		return 1
	}

	return 0
}

func loadDemo(flags *pflag.FlagSet, servers *demo.Servers) (config.Config, policy.PersistedState) {
	proxyListen, _ := flags.GetString("proxy-listen")
	adminListen, _ := flags.GetString("admin-listen")
	trustedListen, _ := flags.GetString("trusted-proxy-listen")
	trustedHeader, _ := flags.GetString("trusted-header")

	cfg, state := demo.BuildConfig(proxyListen, adminListen, servers), demo.BuildState(servers, time.Now())
	if trustedListen != "" {
		cfg.TrustedProxyListen = trustedListen
		if trustedHeader == "" {
			trustedHeader = "X-Demo-User"
		}
		cfg.TrustedHeader = trustedHeader
		for id, user := range state.RuntimeUsers {
			user.Identity = id + "@example.com"
			state.RuntimeUsers[id] = user
		}
	}

	return cfg, state
}

func run() error {
	var configFiles []string

	flags := newServerFlagSet("kapi", &configFiles)
	flags.Bool("demo", false, "Run with built-in mock upstreams and 30 days of synthetic request history")

	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return nil
		}

		return err
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))

	demoMode, _ := flags.GetBool("demo")

	var (
		cfg    config.Config
		engine *policy.Engine
		err    error
	)
	if demoMode {
		demoServers := demo.StartServers()
		defer demoServers.Close()
		var state policy.PersistedState
		cfg, state = loadDemo(flags, demoServers)
		engine = policy.NewInMemory(cfg, state, time.Now)
		logger.Info("starting kapi in demo mode with synthetic history and mock upstreams")
	} else {
		cfg, err = config.Load(configFiles, flags)
		if err != nil {
			return err
		}
		engine, err = policy.New(cfg, cfg.StateFile, time.Now)
		if err != nil {
			return err
		}
	}
	for _, w := range engine.StartupWarnings() {
		logger.Warn(w)
	}

	reg := prometheus.NewRegistry()
	col := metrics.New(engine, reg)

	actStore, err := openHistory(cfg, demoMode, col, logger)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := actStore.Close(); closeErr != nil {
			logger.Warn("activity store close failed", "error", closeErr)
		}
	}()

	if demoMode {
		if err = demo.Seed(actStore, engine, time.Now()); err != nil {
			return err
		}
	}
	seedBudgets(engine.Config().Policy.MaxBudgetWindow(), time.Time{}, actStore, engine, demoMode, logger)

	proxySrv, err := proxy.New(cfg, engine, col, actStore, logger)
	if err != nil {
		return err
	}

	engine.OnConfigChange(func(before, after config.Config) {
		if updateErr := proxySrv.SetUpstreams(after.ResolvedUpstreams()); updateErr != nil {
			logger.Error("failed to use the new upstreams", "error", updateErr)
		}
		oldWindow, newWindow := before.Policy.MaxBudgetWindow(), after.Policy.MaxBudgetWindow()
		if newWindow > oldWindow {
			// When adding the first budget (oldWindow == 0), time.Now() keeps requests that complete
			// while SQLite is being read instead of clearing live usage. Any pre-budget completions
			// from the current partial UTC minute are omitted until the next restart.
			seedBudgets(newWindow, time.Now().Add(-oldWindow), actStore, engine, demoMode, logger)
		}
	})

	ver := buildVersion()
	adminSrv, err := admin.New(engine, reg, actStore, logger)
	if err != nil {
		return err
	}
	adminSrv.SetMeta(admin.Meta{
		Version:          ver,
		DashboardURL:     cfg.UI.DashboardURL,
		ProxyURL:         cfg.UI.ProxyURL,
		ModelURLTemplate: cfg.UI.ModelURLTemplate,
		Config:           &cfg,
	})
	if err = adminSrv.SetMCPRole(cfg.MCP.Role); err != nil {
		return err
	}
	proxySrv.SetPortalHandler(func(w http.ResponseWriter, r *http.Request, id proxy.TrustedIdentity) {
		adminSrv.ServePortal(w, r, admin.PortalCaller{
			UserID:   id.UserID,
			UserName: id.UserName,
			ClientID: id.ClientID,
			Role:     id.Role,
		})
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Best-effort initial model discovery on startup (also runs against mock upstreams in demo mode).
	initCtx, initCancel := context.WithTimeout(ctx, startupRefreshTimeout)
	if refreshErr := proxySrv.RefreshModels(initCtx); refreshErr != nil {
		logger.Warn("initial model discovery failed", "error", refreshErr)
	}
	logger.Info("discovered upstream models", "count", len(engine.Snapshot().DiscoveredModels))
	initCancel()
	proxySrv.StartRuntimePolling(ctx)
	if demoMode {
		demo.StartTraffic(ctx, proxySrv.Handler())
	} else {
		startModelRefreshLoop(ctx, proxySrv)
	}

	servers := buildHTTPServers(cfg, ver, proxySrv, adminSrv)

	context.AfterFunc(ctx, stop) // a second signal ends the process at once

	return serveAndShutdown(ctx, logger, servers)
}

// openHistory opens the history of requests. When the file cannot be used, the history is only in memory.
func openHistory(
	cfg config.Config,
	demoMode bool,
	col *metrics.Collector,
	logger *slog.Logger,
) (*activity.Store, error) {
	opts := activity.Options{
		Path:      cfg.Storage.Path,
		Capacity:  cfg.Storage.ActivityBufferSize,
		Retention: cfg.Storage.Retention,
		Now:       time.Now,
		Logger:    logger,
		OnError:   col.RecordStorageError,

		OldUpstreamID: oldUpstreamID(cfg),
	}
	if demoMode {
		opts.Capacity = demo.ActivityCapacity
	} else if opts.Path != "" && opts.Path != ":memory:" {
		opts.Capacity = 0
	}

	store, err := activity.Open(opts)
	if err == nil {
		return store, nil
	}
	logger.Error(
		"failed to open activity database, falling back to in-memory store",
		"path", cfg.Storage.Path,
		"error", err,
	)
	col.RecordStorageError("open")

	opts.Path, opts.Capacity, opts.OldUpstreamID = ":memory:", cfg.Storage.ActivityBufferSize, ""

	return activity.Open(opts)
}

// oldUpstreamID returns the upstream which gets the history of the upstream "default". Before pools, the ID of the
// first upstream was always "default".
func oldUpstreamID(cfg config.Config) string {
	if _, ok := cfg.Upstreams["default"]; ok {
		return ""
	}
	if len(cfg.DefaultUpstreams) > 0 {
		return cfg.DefaultUpstreams[0]
	}
	if len(cfg.Upstreams) == 1 {
		return slices.Collect(maps.Keys(cfg.Upstreams))[0]
	}

	return ""
}

func startModelRefreshLoop(ctx context.Context, proxySrv *proxy.Server) {
	go func() {
		for {
			interval := modelRefreshInterval
			if !proxySrv.AllUpstreamsDiscovered() {
				interval = modelDiscoveryInterval
			}

			select {
			case <-ctx.Done():
				return
			case <-time.After(interval):
				refreshCtx, cancel := context.WithTimeout(ctx, modelRefreshTimeout)
				_ = proxySrv.RefreshModels(refreshCtx) // it logs when an upstream goes off or comes back
				cancel()
			}
		}
	}()
}

func buildHTTPServers(
	cfg config.Config,
	ver string,
	proxySrv *proxy.Server,
	adminSrv *admin.Server,
) []namedServer {
	servers := []namedServer{
		{
			name: "proxy",
			srv: &http.Server{
				Addr:              cfg.ProxyListen,
				Handler:           proxySrv.Handler(),
				ReadHeaderTimeout: readHeaderTimeout,
				IdleTimeout:       idleTimeout,
			},
			logArgs: []any{"version", ver, "addr", cfg.ProxyListen},
		},
		{
			name: "admin",
			srv: &http.Server{
				Addr:              cfg.AdminListen,
				Handler:           adminSrv.Handler(),
				ReadHeaderTimeout: readHeaderTimeout,
				ReadTimeout:       adminReadTimeout,
				WriteTimeout:      adminWriteTimeout,
				IdleTimeout:       idleTimeout,
			},
			logArgs: []any{"addr", cfg.AdminListen},
		},
	}
	if cfg.TrustedProxyListen != "" {
		servers = append(servers, namedServer{
			name: "trusted-header proxy",
			srv: &http.Server{
				Addr:              cfg.TrustedProxyListen,
				Handler:           proxySrv.TrustedHeaderHandler(),
				ReadHeaderTimeout: readHeaderTimeout,
				IdleTimeout:       idleTimeout,
			},
			logArgs: []any{"addr", cfg.TrustedProxyListen, "header", cfg.TrustedHeader},
		})
	}

	return servers
}

type namedServer struct {
	name    string
	srv     *http.Server
	logArgs []any
}

func serveAndShutdown(ctx context.Context, logger *slog.Logger, servers []namedServer) error {
	g, gCtx := errgroup.WithContext(ctx)

	var running handlerCount
	for _, ns := range servers {
		ns.srv.Handler = running.wrap(ns.srv.Handler)
		g.Go(func() error {
			logger.Info("starting "+ns.name+" listener", ns.logArgs...)
			if err := ns.srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return err
			}

			return nil
		})
	}

	g.Go(func() error {
		<-gCtx.Done()
		logger.Info("shutting down listeners", "timeout", shutdownTimeout.String())

		shutCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		var sg errgroup.Group
		for _, ns := range servers {
			sg.Go(func() error {
				if err := ns.srv.Shutdown(shutCtx); err != nil {
					logger.Warn(ns.name+" graceful shutdown failed, closing listener", "error", err)
					_ = ns.srv.Close()
				}

				return nil
			})
		}

		err := sg.Wait()
		// Close cancels the requests which are still running, but does not wait until they are recorded.
		if !running.wait(handlerExitTimeout) {
			logger.Warn("some requests did not finish after the shutdown timeout, they may be missing in the history")
		}

		return err
	})

	return g.Wait()
}

// handlerCount tracks the HTTP handlers which are running.
type handlerCount struct {
	n atomic.Int64
}

func (c *handlerCount) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.n.Add(1)
		defer c.n.Add(-1)
		next.ServeHTTP(w, r)
	})
}

// wait reports whether all handlers returned within timeout.
func (c *handlerCount) wait(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for c.n.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}

	return true
}

// seedBudgets reads the usage of the budgets from the history, or only the usage before the given time.
func seedBudgets(
	maxWindow time.Duration,
	before time.Time,
	actStore *activity.Store,
	engine *policy.Engine,
	demoMode bool,
	logger *slog.Logger,
) {
	if maxWindow <= 0 {
		return
	}

	if !demoMode && !actStore.IsDisk() {
		logger.Warn("the history is only in memory, so budgets start again after a restart")
	}

	seedCtx, seedCancel := context.WithTimeout(context.Background(), startupRefreshTimeout)
	buckets, seedErr := actStore.LoadActiveTimeBuckets(
		seedCtx,
		time.Now().UTC().Add(-maxWindow).Truncate(time.Minute),
		engine.BudgetResets(),
	)
	seedCancel()
	if seedErr != nil {
		logger.Error("failed to seed budget usage from activity store", "error", seedErr)

		return
	}

	pb := make([]policy.ActiveTimeBucket, 0, len(buckets))
	for _, b := range buckets {
		pb = append(pb, policy.ActiveTimeBucket{
			UserID:        b.UserID,
			Minute:        b.Minute,
			DurationNs:    b.DurationNs,
			ResetFiltered: b.ResetFiltered,
		})
	}
	engine.SeedBudgetUsageBefore(pb, before)
}
