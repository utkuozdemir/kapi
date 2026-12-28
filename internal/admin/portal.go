package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/web"
)

const portalScopeMetaTag = `<meta name="kapi-scope" content="portal">`

// PortalCaller identifies the authenticated user and client accessing the member portal.
type PortalCaller struct {
	UserID   string
	UserName string
	ClientID string
	Role     config.Role
}

type portalCallerKey struct{}

func callerFromContext(ctx context.Context) (PortalCaller, bool) {
	c, ok := ctx.Value(portalCallerKey{}).(PortalCaller)

	return c, ok
}

// ServePortal serves the member self-service portal UI and API for an authenticated caller.
// It is mounted only on --trusted-proxy-listen and never exposes admin routes or /metrics.
func (s *Server) ServePortal(w http.ResponseWriter, r *http.Request, caller PortalCaller) {
	if r.URL.Path == apiPrefix || strings.HasPrefix(r.URL.Path, apiPrefix+"/") {
		w.Header().Set("Cache-Control", "no-store")
	}
	ctx := context.WithValue(r.Context(), portalCallerKey{}, caller)
	s.portalMux.ServeHTTP(w, r.WithContext(ctx))
}

// handleViewAs answers with the portal API as one user, for "View as" in the admin UI. It is mounted only for GET, so an
// admin cannot change anything in the name of the user.
func (s *Server) handleViewAs(w http.ResponseWriter, r *http.Request) {
	users := s.engine.Snapshot().Users
	i := slices.IndexFunc(users, func(u policy.UserSnapshot) bool { return u.ID == r.PathValue("user") })
	if i < 0 {
		writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown user %q", r.PathValue("user")))

		return
	}
	user := users[i]

	caller := PortalCaller{UserID: user.ID, UserName: user.Name, Role: user.Role}
	for _, cl := range user.Clients {
		if caller.ClientID == "" || cl.ID == config.TrustedClientID(user.ID) {
			caller.ClientID = cl.ID
		}
	}

	portal := r.Clone(r.Context())
	portal.URL.Path, portal.URL.RawPath = apiPrefix+"/"+r.PathValue("path"), ""
	s.ServePortal(w, portal, caller)
}

func (s *Server) buildPortalMux() http.Handler {
	mux := http.NewServeMux()
	mux.Handle(apiPrefix+"/", s.portalAPI)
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
		"GET /activity",
		"GET /usage",
		"GET /connect",
	} {
		mux.HandleFunc(route, s.handlePortalSPA)
	}

	return mux
}

func (s *Server) handlePortalSPA(w http.ResponseWriter, _ *http.Request) {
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

	injected := injectPortalScopeMeta(body)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	_, _ = w.Write(injected)
}

func injectPortalScopeMeta(html []byte) []byte {
	const marker = "</head>"
	idx := bytes.Index(bytes.ToLower(html), []byte(marker))
	if idx < 0 {
		return html
	}

	var out bytes.Buffer
	out.Grow(len(html) + len(portalScopeMetaTag) + 1)
	out.Write(html[:idx])
	out.WriteString(portalScopeMetaTag)
	out.WriteByte('\n')
	out.Write(html[idx:])

	return out.Bytes()
}

func (s *Server) portalAPIHandler() (http.Handler, error) {
	doc, err := loadAndValidateSpec("portal API", portalapi.Spec)
	if err != nil {
		return nil, err
	}

	strict := portalapi.NewStrictHandlerWithOptions(portalControlAPI{s: s},
		[]portalapi.StrictMiddlewareFunc{s.logPortalAPIWrite, rejectUnknownQuery(doc)},
		portalapi.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  strictRequestErrorHandler,
			ResponseErrorHandlerFunc: s.writePortalAPIErrorFor,
		})

	mux := http.NewServeMux()
	portalapi.HandlerWithOptions(strict, portalapi.StdHTTPServerOptions{
		BaseURL:    apiPrefix,
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		},
	})

	return wrapValidatedMux(doc, mux), nil
}

func (s *Server) logPortalAPIWrite(f portalapi.StrictHandlerFunc, operationID string) portalapi.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		resp, err := f(ctx, w, r, request)
		if err == nil && r.Method != http.MethodGet {
			caller, _ := callerFromContext(ctx)
			req, _ := json.Marshal(request) //nolint:errchkjson // generated request types always marshal
			s.logger.Info("portal API change",
				"operation", operationID,
				"user", caller.UserID,
				"client", caller.ClientID,
				"request", string(req),
				"remote", r.RemoteAddr,
			)
		}

		return resp, err
	}
}

func (s *Server) writePortalAPIErrorFor(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError

	switch {
	case errors.As(err, &ae):
		writeAPIError(w, ae.status, ae.code, ae.msg)
	case errors.Is(err, policy.ErrCallerPaused),
		errors.Is(err, policy.ErrAPIKeysDisabled):
		writeAPIError(w, http.StatusForbidden, "forbidden", err.Error())
	case errors.Is(err, policy.ErrInvalidAPIKeyName):
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, policy.ErrAPIKeyLimitReached):
		writeAPIError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, policy.ErrPoolNotFound),
		errors.Is(err, policy.ErrUnknownUser),
		errors.Is(err, policy.ErrUnknownAPIKey):
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
	default:
		s.logger.Error("portal API request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}
