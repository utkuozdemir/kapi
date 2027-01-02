package admin

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/mcpserver"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/web"
)

//go:embed static/logo.png static/logo-small.svg static/favicon.svg static/favicon-32.png static/apple-touch-icon.png static/manifest.webmanifest static/icon-192.png static/icon-512.png
var assets embed.FS

// Meta holds optional display metadata returned by the Control API.
type Meta struct {
	Version          string
	DashboardURL     string
	ProxyURL         string
	ModelURLTemplate string
	Config           *config.Config // from the config files
}

// Server serves the loginless admin UI, Control API, Prometheus /metrics, and /healthz on --admin-listen.
type Server struct {
	engine    *policy.Engine
	gatherer  prometheus.Gatherer
	activity  *activity.Store
	logger    *slog.Logger
	uiFS      fs.FS
	api       http.Handler
	mcp       http.Handler
	portalAPI http.Handler
	portalMux http.Handler
	meta      Meta
}

// SetMeta configures optional display metadata (version, links) for the Control API.
func (s *Server) SetMeta(m Meta) {
	s.meta = m
}

// SetMCPRole configures the optional stateless Streamable HTTP /mcp endpoint on --admin-listen.
func (s *Server) SetMCPRole(role config.MCPRole) error {
	h, err := mcpserver.NewHandler(s.api, s.meta.Version, role)
	if err != nil {
		return err
	}
	s.mcp = h

	return nil
}

// SetUIFS overrides the embedded UI filesystem. Intended for tests.
func (s *Server) SetUIFS(fsys fs.FS) {
	s.uiFS = fsys
}

// New constructs an admin Server.
func New(
	engine *policy.Engine,
	gatherer prometheus.Gatherer,
	store *activity.Store,
	logger *slog.Logger,
) (*Server, error) {
	uiFS, err := web.DistFS()
	if err != nil {
		return nil, fmt.Errorf("load embedded UI assets: %w", err)
	}

	if logger == nil {
		logger = slog.Default()
	}

	s := &Server{
		engine:   engine,
		gatherer: gatherer,
		activity: store,
		logger:   logger,
		uiFS:     uiFS,
	}

	if s.api, err = s.apiHandler(); err != nil {
		return nil, err
	}

	if s.portalAPI, err = s.portalAPIHandler(); err != nil {
		return nil, err
	}

	s.portalMux = s.buildPortalMux()

	return s, nil
}

type statusTrackWriter struct {
	http.ResponseWriter

	wroteHeader bool
}

func (w *statusTrackWriter) WriteHeader(code int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusTrackWriter) Write(p []byte) (int, error) {
	w.wroteHeader = true

	return w.ResponseWriter.Write(p)
}

func (w *statusTrackWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Handler returns the HTTP handler for --admin-listen, protected by CrossOriginProtection and checkHost.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok\n"))
	})

	if s.gatherer != nil {
		mux.Handle("GET /metrics", promhttp.HandlerFor(s.gatherer, promhttp.HandlerOpts{}))
	}

	mux.Handle(apiPrefix+"/", s.api)
	mux.HandleFunc("GET "+apiPrefix+"/users/{user}/portal/{path...}", s.handleViewAs)
	if s.mcp != nil {
		mux.Handle("/mcp", s.mcp)
	}
	mux.Handle("GET /static/", http.FileServerFS(assets))
	mux.HandleFunc("GET /manifest.webmanifest", serveManifest)
	mux.HandleFunc("GET /apple-touch-icon.png", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "static/apple-touch-icon.png")
	})
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "static/favicon-32.png")
	})
	mux.HandleFunc("GET /assets/", s.handleUIAsset)

	for _, route := range []string{
		"GET /{$}",
		"GET /users",
		"GET /models",
		"GET /upstreams",
		"GET /activity",
		"GET /usage",
		"GET /connect",
		"GET /settings",
	} {
		mux.HandleFunc(route, s.handleSPA)
	}

	cop := http.NewCrossOriginProtection()
	cop.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusForbidden, "cross-origin request rejected")
	}))

	var adminHosts []string
	if s.meta.Config != nil {
		adminHosts = s.meta.Config.AdminHosts
	}
	protected := checkHost(adminHosts, cop.Handler(mux))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tw := &statusTrackWriter{ResponseWriter: w}
		defer func() {
			if rec := recover(); rec != nil {
				if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					panic(rec)
				}

				s.logger.Error("panic recovered in admin handler",
					"method", r.Method,
					"path", r.URL.Path,
					"panic", rec,
					"stack", string(debug.Stack()),
				)

				if !tw.wroteHeader {
					writeError(tw, r, http.StatusInternalServerError, "internal server error")
				}
			}
		}()

		protected.ServeHTTP(tw, r)
	})
}

func serveManifest(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	http.ServeFileFS(w, r, assets, "static/manifest.webmanifest")
}

func (s *Server) handleUIAsset(w http.ResponseWriter, r *http.Request) {
	if s.uiFS == nil {
		http.NotFound(w, r)

		return
	}

	name := path.Clean(strings.TrimPrefix(r.URL.Path, "/"))
	if !strings.HasPrefix(name, "assets/") || !fs.ValidPath(name) {
		http.NotFound(w, r)

		return
	}

	info, err := fs.Stat(s.uiFS, name)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)

		return
	}

	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFileFS(w, r, s.uiFS, name) //nolint:gosec // cleaned, prefixed with assets/, validated with fs.ValidPath
}

func (s *Server) handleSPA(w http.ResponseWriter, _ *http.Request) {
	if !web.HasBuild(s.uiFS) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("kapi UI assets are not built. Run 'task web' and rebuild.\n"))

		return
	}

	body, err := fs.ReadFile(s.uiFS, "index.html")
	if err != nil {
		s.logger.Error("read embedded index.html failed", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)

		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

// writeError answers with the Control API's JSON error shape under /api/v1, and with plain text elsewhere.
func writeError(w http.ResponseWriter, r *http.Request, status int, msg string) {
	if isAPIPath(r.URL.Path) {
		writeAPIError(w, status, codeForStatus(status), msg)

		return
	}

	http.Error(w, msg, status)
}

func formatCooldown(d time.Duration) string {
	if d <= 0 {
		return "0s"
	}

	if d%time.Minute == 0 {
		return fmt.Sprintf("%dm", int(d/time.Minute))
	}

	return d.String()
}

var hfRepoPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)

// resolveModelURL returns the page of a model. The upstream is not part of the name there.
func resolveModelURL(modelID, explicitURL, tmpl, upstreamType string) string {
	_, id := config.SplitModelID(modelID)
	if u := strings.TrimSpace(explicitURL); u != "" {
		return config.RedactURLKeepQuery(u)
	}

	if upstreamType == "openrouter" {
		return "https://openrouter.ai/" + id
	}

	if hfRepoPattern.MatchString(id) && !strings.Contains(id, "..") {
		return "https://huggingface.co/" + id
	}

	if tmpl != "" {
		esc := url.QueryEscape(id)
		candidate := strings.ReplaceAll(tmpl, "{{.ID}}", esc)
		candidate = strings.ReplaceAll(candidate, "{id}", esc)
		if parsed, err := url.Parse(candidate); err == nil &&
			(parsed.Scheme == "http" || parsed.Scheme == "https") &&
			parsed.Host != "" {
			return config.RedactURLKeepQuery(candidate)
		}
	}

	return ""
}

func computeOverallRanks(discovered []string, models map[string]config.ModelConfig) (map[string]int, int) {
	if len(models) == 0 {
		return nil, 0
	}

	var scored []struct {
		id    string
		score int
	}
	for _, m := range discovered {
		if mc, ok := models[m]; ok && mc.Scores.Overall != nil {
			scored = append(scored, struct {
				id    string
				score int
			}{id: m, score: *mc.Scores.Overall})
		}
	}

	if len(scored) < 2 {
		return nil, len(scored)
	}

	ranks := make(map[string]int, len(scored))
	for _, cur := range scored {
		rank := 1
		for _, other := range scored {
			if other.score > cur.score {
				rank++
			}
		}

		ranks[cur.id] = rank
	}

	return ranks, len(scored)
}
