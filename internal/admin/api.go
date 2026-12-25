package admin

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/routers"
	middleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	apiPrefix         = "/api/v1"
	maxAdminBodyBytes = 64 << 10 // 64 KiB
)

// apiError is an error with the HTTP status and code the Control API answers it with.
type apiError struct {
	status int
	code   string
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func badRequest(format string, args ...any) error {
	return &apiError{status: http.StatusBadRequest, code: "invalid_request", msg: fmt.Sprintf(format, args...)}
}

// apiHandler serves the Control API under /api/v1. Every request is validated against the OpenAPI
// document before it reaches the generated router, so handlers only check what the schema cannot express.
func loadAndValidateSpec(name string, raw []byte) (*openapi3.T, error) {
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		return nil, fmt.Errorf("load %s spec: %w", name, err)
	}

	if err = doc.Validate(context.Background()); err != nil {
		return nil, fmt.Errorf("validate %s spec: %w", name, err)
	}

	return doc, nil
}

func declaredQueryParams(doc *openapi3.T) map[string]map[string]bool {
	declared := map[string]map[string]bool{}

	for _, item := range doc.Paths.Map() {
		for _, op := range item.Operations() {
			names := map[string]bool{}

			for _, p := range append(item.Parameters, op.Parameters...) {
				if p.Value.In == openapi3.ParameterInQuery {
					names[p.Value.Name] = true
				}
			}

			declared[strings.ToLower(op.OperationID)] = names
		}
	}

	return declared
}

func checkKnownQuery(declared map[string]map[string]bool, operationID string, r *http.Request) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return badRequest("invalid query string")
	}

	names := declared[strings.ToLower(operationID)]
	for name := range query {
		if !names[name] {
			return badRequest("unknown query parameter %q", name)
		}
	}

	return nil
}

func strictRequestErrorHandler(w http.ResponseWriter, _ *http.Request, err error) {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeAPIError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds limit")

		return
	}

	writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
}

func wrapValidatedMux(doc *openapi3.T, mux http.Handler) http.Handler {
	validator := middleware.OapiRequestValidatorWithOptions(doc, &middleware.Options{
		SilenceServersWarning: true,
		ErrorHandlerWithOpts: func(
			_ context.Context, err error, w http.ResponseWriter, _ *http.Request, opts middleware.ErrorHandlerOpts,
		) {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				writeAPIError(w, http.StatusRequestEntityTooLarge, "request_too_large", "request body exceeds limit")

				return
			}

			status := opts.StatusCode
			if errors.Is(err, routers.ErrMethodNotAllowed) { // the middleware reports every route miss as 404
				status = http.StatusMethodNotAllowed
			}

			// kin-openapi appends the schema and the offending value on the following lines.
			msg, _, _ := strings.Cut(err.Error(), "\n")
			writeAPIError(w, status, codeForStatus(status), msg)
		},
	})

	validated := validator(mux)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, maxAdminBodyBytes)

		// curl -H 'Content-Type: application/json' without -d would otherwise fail to decode an empty body.
		if r.ContentLength == 0 {
			r.Header.Del("Content-Type")
		}

		validated.ServeHTTP(w, r)
	})
}

func (s *Server) apiHandler() (http.Handler, error) {
	doc, err := loadAndValidateSpec("control API", api.Spec)
	if err != nil {
		return nil, err
	}

	// The last middleware runs first, so unknown query parameters are rejected before anything changes.
	strict := api.NewStrictHandlerWithOptions(controlAPI{s: s},
		[]api.StrictMiddlewareFunc{s.logAPIWrite, rejectUnknownQuery(doc)},
		api.StrictHTTPServerOptions{
			RequestErrorHandlerFunc:  strictRequestErrorHandler,
			ResponseErrorHandlerFunc: s.writeAPIErrorFor,
		})

	mux := http.NewServeMux()
	api.HandlerWithOptions(strict, api.StdHTTPServerOptions{
		BaseURL:    apiPrefix,
		BaseRouter: mux,
		ErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
		},
	})

	return wrapValidatedMux(doc, mux), nil
}

// rejectUnknownQuery fails a request with a query parameter its operation does not declare. The validator
// ignores those, and a typo such as DELETE /requests?pools=host_a would otherwise drop the filter and cancel the
// requests of every pool.
func rejectUnknownQuery(doc *openapi3.T) api.StrictMiddlewareFunc {
	declared := declaredQueryParams(doc)

	return func(f api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			if err := checkKnownQuery(declared, operationID, r); err != nil {
				return nil, err
			}

			return f(ctx, w, r, request)
		}
	}
}

// logAPIWrite logs every successful change made through the API, since the API has no login.
func (s *Server) logAPIWrite(f api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
		resp, err := f(ctx, w, r, request)
		if err == nil && r.Method != http.MethodGet && operationID != "TestUpstream" {
			s.logger.Info("control API change",
				"operation", operationID,
				"request", requestLog(request),
				"remote", r.RemoteAddr,
			)
		}

		return resp, err
	}
}

func (s *Server) writeAPIErrorFor(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError

	switch {
	case errors.As(err, &ae):
		writeAPIError(w, ae.status, ae.code, ae.msg)
	case errors.Is(err, policy.ErrConfigOwned), errors.Is(err, policy.ErrExists):
		writeAPIError(w, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, policy.ErrInvalidDisplayName),
		errors.Is(err, policy.ErrInvalidSetting),
		errors.Is(err, policy.ErrInvalidAPIKeyName),
		errors.Is(err, policy.ErrInvalidCapacity),
		errors.Is(err, policy.ErrInvalidAccessLevel):
		writeAPIError(w, http.StatusBadRequest, "invalid_request", err.Error())
	case errors.Is(err, policy.ErrUnknownUser),
		errors.Is(err, policy.ErrUnknownBudget),
		errors.Is(err, policy.ErrUnknownUpstream),
		errors.Is(err, policy.ErrPoolNotFound),
		errors.Is(err, policy.ErrUnknownModel),
		errors.Is(err, policy.ErrUnknownClient),
		errors.Is(err, policy.ErrUnknownAPIKey):
		writeAPIError(w, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, policy.ErrModelInUse),
		errors.Is(err, policy.ErrDisplayNameTaken):
		writeAPIError(w, http.StatusConflict, "conflict", err.Error())
	default:
		s.logger.Error("control API request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal_error", err.Error())
	}
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "invalid_request"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusRequestEntityTooLarge:
		return "request_too_large"
	default:
		return "internal_error"
	}
}

// writeAPIError writes the OpenAI-style error shape the proxy listener also uses.
func writeAPIError(w http.ResponseWriter, status int, code, msg string) {
	errType := "invalid_request_error"
	if status >= http.StatusInternalServerError {
		errType = "server_error"
	}

	var payload api.Error

	payload.Error.Code = code
	payload.Error.Message = msg
	payload.Error.Type = errType

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(payload); err != nil {
		return
	}
}

func isAPIPath(path string) bool {
	return path == apiPrefix || strings.HasPrefix(path, apiPrefix+"/")
}

// parseDuration parses an optional duration field. A missing field returns 0, which callers treat as
// indefinite. A present field must be greater than zero, because the engine reads zero as indefinite too.
func parseDuration(field string, raw *string) (time.Duration, error) {
	if raw == nil {
		return 0, nil
	}

	d, err := time.ParseDuration(*raw)
	if err != nil || d <= 0 {
		return 0, badRequest("%s must be a duration greater than zero, such as 30m or 2h", field)
	}

	return d, nil
}

func deref[T any](v *T) T {
	if v == nil {
		return *new(T)
	}

	return *v
}

func optional[T comparable](v T) *T {
	var zero T
	if v == zero {
		return nil
	}

	return &v
}

func formatRetention(d time.Duration) string {
	if d <= 0 {
		return "disabled"
	}

	const day = 24 * time.Hour
	if d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}

	return d.String()
}

// controlAPI implements the generated api.StrictServerInterface on top of the policy engine.
type controlAPI struct {
	s *Server
}

var _ api.StrictServerInterface = controlAPI{}

func (c controlAPI) GetOpenAPISpec(
	context.Context, api.GetOpenAPISpecRequestObject,
) (api.GetOpenAPISpecResponseObject, error) {
	return api.GetOpenAPISpec200ApplicationyamlResponse{
		Body:          bytes.NewReader(api.Spec),
		ContentLength: int64(len(api.Spec)),
	}, nil
}

func (c controlAPI) GetStatus(_ context.Context, _ api.GetStatusRequestObject) (api.GetStatusResponseObject, error) {
	return api.GetStatus200JSONResponse(c.s.buildStatus()), nil
}

func (c controlAPI) ListActivity(
	_ context.Context, req api.ListActivityRequestObject,
) (api.ListActivityResponseObject, error) {
	q := activity.Query{}
	if req.Params.User != nil {
		q.User = *req.Params.User
	}

	if req.Params.Client != nil {
		q.Client = *req.Params.Client
	}

	if req.Params.Model != nil {
		q.Model = *req.Params.Model
	}

	if req.Params.Kind != nil {
		q.Kind = activity.Kind(*req.Params.Kind)
	}

	if req.Params.Endpoint != nil {
		q.Endpoint = *req.Params.Endpoint
	}

	if req.Params.Result != nil {
		q.Result = activity.ResultFilter(*req.Params.Result)
	}

	if req.Params.Reason != nil {
		q.Reason = *req.Params.Reason
	}

	if req.Params.Since != nil {
		q.Since = *req.Params.Since
	}

	if req.Params.Until != nil {
		q.Until = *req.Params.Until
	}

	if req.Params.Sort != nil {
		q.Sort = activity.SortOrder(*req.Params.Sort)
	}

	if req.Params.Before != nil {
		q.Before = uint64(*req.Params.Before) //nolint:gosec // schema requires >= 1
	}

	if req.Params.After != nil {
		q.After = uint64(*req.Params.After) //nolint:gosec // schema requires >= 1
	}

	if req.Params.Limit != nil {
		q.Limit = *req.Params.Limit
	}

	portalView := req.Params.PortalView != nil && *req.Params.PortalView
	if portalView && q.User != "" {
		q.ScopeSummaryToUser = true
	}

	var page activity.Page
	if c.s.activity != nil {
		page = c.s.activity.Query(q)
	} else {
		page.Events = []activity.Record{}
	}

	capacity := page.Capacity
	var admins map[string]bool
	if portalView {
		capacity = 0
		admins = c.s.adminUserSet()
	}

	out := api.ActivityPage{
		Total:    page.Total,
		Denied:   page.Denied,
		Matched:  page.Matched,
		Capacity: capacity,
		OldestAt: optional(page.OldestAt),
		Events:   make([]api.ActivityEvent, 0, len(page.Events)),
	}
	if page.NextBefore > 0 {
		nb := int64(page.NextBefore) //nolint:gosec // sequence counter never reaches 2^63
		out.NextBefore = &nb
	}

	for _, ev := range page.Events {
		e := apiActivityEvent(ev)
		if portalView {
			e.ReasonDetail = redactActivityReasonDetail(ev.Reason, ev.ReasonDetail, admins[ev.UserID])
		}
		out.Events = append(out.Events, e)
	}

	return api.ListActivity200JSONResponse(out), nil
}

func (c controlAPI) GetActivity(
	_ context.Context, req api.GetActivityRequestObject,
) (api.GetActivityResponseObject, error) {
	if c.s.activity == nil {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	rec, ok := c.s.activity.Get(uint64(req.Id)) //nolint:gosec // schema requires >= 1
	if !ok {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	ev := apiActivityEvent(rec)
	if req.Params.PortalView != nil && *req.Params.PortalView {
		ev.ReasonDetail = redactActivityReasonDetail(rec.Reason, rec.ReasonDetail, c.s.adminUserSet()[rec.UserID])
	}

	return api.GetActivity200JSONResponse(ev), nil
}

func (c controlAPI) GetConfig(
	context.Context, api.GetConfigRequestObject,
) (api.GetConfigResponseObject, error) {
	return api.GetConfig200JSONResponse(c.s.buildConfigSummary()), nil
}

func (c controlAPI) EnableMaintenance(
	_ context.Context, req api.EnableMaintenanceRequestObject,
) (api.EnableMaintenanceResponseObject, error) {
	var reason string
	if req.Body != nil {
		reason = deref(req.Body.Reason)
	}

	if err := c.s.engine.SetMaintenance(true, reason); err != nil {
		return nil, err
	}

	return api.EnableMaintenance204Response{}, nil
}

func (c controlAPI) DisableMaintenance(
	context.Context, api.DisableMaintenanceRequestObject,
) (api.DisableMaintenanceResponseObject, error) {
	if err := c.s.engine.SetMaintenance(false, ""); err != nil {
		return nil, err
	}

	return api.DisableMaintenance204Response{}, nil
}

func (c controlAPI) SetAccessLevel(
	_ context.Context, req api.SetAccessLevelRequestObject,
) (api.SetAccessLevelResponseObject, error) {
	dur, err := parseDuration("duration", req.Body.Duration)
	if err != nil {
		return nil, err
	}
	if req.Body.Indefinite != nil && *req.Body.Indefinite {
		if dur != 0 {
			return nil, badRequest("set either duration or indefinite, not both")
		}
		dur = policy.Indefinitely
	}

	if err := c.s.engine.SetAccessLevel(
		req.Body.Pool, req.User, policy.AccessLevel(req.Body.Level), dur,
	); err != nil {
		return nil, err
	}

	return api.SetAccessLevel204Response{}, nil
}

func (c controlAPI) PauseUser(_ context.Context, req api.PauseUserRequestObject) (api.PauseUserResponseObject, error) {
	var (
		dur    time.Duration
		reason string
	)

	if req.Body != nil {
		var err error
		if dur, err = parseDuration("duration", req.Body.Duration); err != nil {
			return nil, err
		}

		reason = deref(req.Body.Reason)
	}

	if err := c.s.engine.SetUserPauseWithReason(req.User, dur, "", reason); err != nil {
		return nil, err
	}

	return api.PauseUser204Response{}, nil
}

func (c controlAPI) ResumeUser(
	_ context.Context,
	req api.ResumeUserRequestObject,
) (api.ResumeUserResponseObject, error) {
	if err := c.s.engine.SetUserPauseWithReason(req.User, 0, "off", ""); err != nil {
		return nil, err
	}

	return api.ResumeUser204Response{}, nil
}

func (c controlAPI) SetBudgetEnforced(
	_ context.Context, req api.SetBudgetEnforcedRequestObject,
) (api.SetBudgetEnforcedResponseObject, error) {
	if err := c.s.engine.SetBudgetEnforced(req.User, req.Budget, req.Body.Enforced); err != nil {
		return nil, err
	}

	return api.SetBudgetEnforced204Response{}, nil
}

func (c controlAPI) ResetUserBudgets(
	_ context.Context, req api.ResetUserBudgetsRequestObject,
) (api.ResetUserBudgetsResponseObject, error) {
	if err := c.s.engine.ResetUserBudgets(req.User); err != nil {
		return nil, err
	}

	return api.ResetUserBudgets204Response{}, nil
}

func (c controlAPI) DeleteClient(
	_ context.Context, req api.DeleteClientRequestObject,
) (api.DeleteClientResponseObject, error) {
	if err := c.s.engine.RevokeAPIKey(req.Id, ""); err != nil {
		return nil, err
	}

	return api.DeleteClient204Response{}, nil
}

func (c controlAPI) GetUserPortalPreview(
	_ context.Context, req api.GetUserPortalPreviewRequestObject,
) (api.GetUserPortalPreviewResponseObject, error) {
	snap := c.s.engine.Snapshot()
	var user *policy.UserSnapshot
	for i := range snap.Users {
		if snap.Users[i].ID == req.User {
			user = &snap.Users[i]
			break
		}
	}
	if user == nil {
		return nil, fmt.Errorf("%w %q", policy.ErrUnknownUser, req.User)
	}

	clientID := ""
	for _, cl := range user.Clients {
		if cl.ID == config.TrustedClientID(user.ID) {
			clientID = cl.ID
			break
		}
		if clientID == "" {
			clientID = cl.ID
		}
	}

	ms := c.s.buildMemberStatus(PortalCaller{
		UserID:   user.ID,
		UserName: user.Name,
		ClientID: clientID,
		Role:     user.Role,
	})
	var out api.GetUserPortalPreview200JSONResponse
	if err := remarshal(ms, &out); err != nil {
		return nil, err
	}

	return out, nil
}

func (c controlAPI) SetModelAccess(
	_ context.Context, req api.SetModelAccessRequestObject,
) (api.SetModelAccessResponseObject, error) {
	body := req.Body
	all := body.All != nil && *body.All
	clearOverrides := body.ClearOverrides != nil && *body.ClearOverrides

	if (body.Model != nil) == all {
		return nil, badRequest("exactly one of model or all: true must be set")
	}

	if all {
		if err := c.s.engine.SetAllModelsMemberEnabledWithOptions(body.MemberEnabled, clearOverrides); err != nil {
			return nil, err
		}

		return api.SetModelAccess204Response{}, nil
	}

	if err := c.s.engine.SetModelMemberEnabledWithOptions(*body.Model, body.MemberEnabled, clearOverrides); err != nil {
		return nil, err
	}

	return api.SetModelAccess204Response{}, nil
}

func (c controlAPI) SetUserModelAccess(
	_ context.Context, req api.SetUserModelAccessRequestObject,
) (api.SetUserModelAccessResponseObject, error) {
	rules := make([]policy.UserModelAccessRule, 0, len(req.Body.Rules))
	for _, r := range req.Body.Rules {
		rules = append(rules, policy.UserModelAccessRule{
			User:   r.User,
			Model:  r.Model,
			Access: policy.ModelAccess(r.Access),
		})
	}

	if err := c.s.engine.SetUserModelAccessBatch(rules); err != nil {
		return nil, err
	}

	return api.SetUserModelAccess204Response{}, nil
}

func (c controlAPI) PruneModel(
	_ context.Context,
	req api.PruneModelRequestObject,
) (api.PruneModelResponseObject, error) {
	if err := c.s.engine.PruneModel(req.Params.Model); err != nil {
		return nil, err
	}

	return api.PruneModel204Response{}, nil
}

func (c controlAPI) SetPoolCapacity(
	_ context.Context, req api.SetPoolCapacityRequestObject,
) (api.SetPoolCapacityResponseObject, error) {
	var timeout *time.Duration
	if req.Body.QueueTimeout != nil {
		d, err := time.ParseDuration(strings.TrimSpace(*req.Body.QueueTimeout))
		if err != nil || d < 0 {
			return nil, &apiError{
				status: http.StatusBadRequest,
				code:   "invalid_request",
				msg:    "queue_timeout must be a Go duration, 0s turns the queue off",
			}
		}
		timeout = &d
	}

	if err := c.s.engine.SetPoolCapacity(
		req.Pool,
		req.Body.MaxConcurrentRequests,
		timeout,
	); err != nil {
		return nil, err
	}

	return api.SetPoolCapacity204Response{}, nil
}

func (c controlAPI) ResetPoolCapacity(
	_ context.Context, req api.ResetPoolCapacityRequestObject,
) (api.ResetPoolCapacityResponseObject, error) {
	if err := c.s.engine.ResetPoolCapacity(req.Pool); err != nil {
		return nil, err
	}

	return api.ResetPoolCapacity204Response{}, nil
}

func (c controlAPI) CancelRunningRequests(
	_ context.Context, req api.CancelRunningRequestsRequestObject,
) (api.CancelRunningRequestsResponseObject, error) {
	poolID := deref(req.Params.Pool)
	if err := c.s.engine.ValidatePool(poolID); err != nil {
		return nil, err
	}

	return api.CancelRunningRequests200JSONResponse{Canceled: c.s.engine.CancelRunningRequestsInPool(poolID)}, nil
}

func (c controlAPI) CancelRequest(
	_ context.Context, req api.CancelRequestRequestObject,
) (api.CancelRequestResponseObject, error) {
	if !c.s.engine.CancelRequest(uint64(req.Id)) { //nolint:gosec // the schema requires id >= 1
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "request already finished"}
	}

	return api.CancelRequest204Response{}, nil
}

func (s *Server) buildStatus() api.Status {
	snap := s.engine.Snapshot()

	ver := s.meta.Version
	if ver == "" {
		ver = "dev"
	}

	st := api.Status{
		Version: ver,
		Now:     snap.Now,
		Maintenance: api.Maintenance{
			Enabled: snap.Maintenance,
			Reason:  optional(snap.MaintenanceReason),
		},
		Upstreams:       make([]api.Upstream, 0, len(snap.Upstreams)),
		Pools:           make([]api.PoolStatus, 0, len(snap.Pools)),
		Users:           make([]api.User, 0, len(snap.Users)),
		Models:          make([]api.Model, 0, len(snap.DiscoveredModels)),
		UserModelAccess: make([]api.UserModelAccessRule, 0, len(snap.UserModelAccess)),
		StaleModels:     append([]string{}, snap.StaleModels...),
		Requests:        make([]api.ActiveRequest, 0, len(snap.ActiveRequestList)),
	}

	for _, r := range snap.UserModelAccess {
		st.UserModelAccess = append(st.UserModelAccess, api.UserModelAccessRule{
			User:   r.User,
			Model:  r.Model,
			Access: api.ModelAccess(r.Access),
		})
	}

	if s.meta.DashboardURL != "" || s.meta.ProxyURL != "" {
		st.Ui = &api.StatusUI{
			DashboardUrl: optional(config.RedactURLKeepQuery(s.meta.DashboardURL)),
			ProxyUrl:     optional(config.RedactURLKeepQuery(s.meta.ProxyURL)),
		}
	}

	for _, u := range snap.Users {
		st.Users = append(st.Users, apiUser(snap, u))
	}

	for _, u := range snap.Upstreams {
		st.Upstreams = append(st.Upstreams, api.Upstream{
			Id:         u.ID,
			Name:       u.Name,
			Type:       u.Type,
			Pool:       u.Pool,
			Url:        config.RedactURL(u.URL),
			Healthy:    u.Healthy,
			CheckedAt:  optional(u.LastCheck),
			Error:      optional(u.LastError),
			ModelCount: modelCount(u.UpstreamHealth),
			Runtime:    apiUpstreamRuntime(snap.UpstreamRuntime, u.ID),
		})
	}
	for _, p := range snap.Pools {
		st.Pools = append(st.Pools, apiPoolStatus(p))
	}

	models := s.engine.Config().Models
	ranks, scoredTotal := computeOverallRanks(snap.DiscoveredModels, models)
	for _, m := range snap.DiscoveredModels {
		st.Models = append(st.Models, s.buildAdminModel(snap, m, models[m], ranks, scoredTotal))
	}

	st.Requests = buildAdminActiveRequests(snap.ActiveRequestList)
	if len(snap.QueuedRequests) > 0 {
		queue := buildAdminQueuedRequests(snap.QueuedRequests)
		st.Queue = &queue
	}

	return st
}

func (s *Server) buildAdminModel(
	snap policy.Snapshot, m string, mc config.ModelConfig, ranks map[string]int, scoredTotal int,
) api.Model {
	kind := api.Chat
	if mc.Kind != "" {
		kind = api.ModelKind(mc.Kind)
	} else if dk := snap.ModelKinds[m]; dk != "" {
		kind = api.ModelKind(dk)
	}
	upstreamID, _ := config.SplitModelID(m)
	am := api.Model{
		Id:                    m,
		Kind:                  &kind,
		ShortName:             optional(snap.ModelShortNames[m]),
		Upstream:              upstreamID,
		MemberEnabled:         snap.ModelMemberEnabled[m],
		MemberAccessChangedAt: optional(snap.ModelMemberChangedAt[m]),
		LastUsed:              optional(snap.ModelLastUsed[m]),
		Url: optional(
			resolveModelURL(m, mc.URL, s.meta.ModelURLTemplate, upstreamType(snap, upstreamID)),
		),
		Runtime: apiModelRuntime(snap.ModelRuntime, m),
	}

	tags := make([]string, 0, len(mc.Tags))
	for _, raw := range mc.Tags {
		if t := strings.TrimSpace(raw); t != "" {
			tags = append(tags, t)
		}
	}
	if len(tags) > 0 {
		am.Tags = &tags
	}

	if mc.Scores.HasAny() {
		sc := &api.ModelScores{
			Overall: mc.Scores.Overall,
			Coding:  mc.Scores.Coding,
			General: mc.Scores.General,
			Source:  optional(strings.TrimSpace(mc.Scores.Source)),
			Url:     optional(strings.TrimSpace(mc.Scores.URL)),
		}
		if r := ranks[m]; r > 0 && scoredTotal >= 2 {
			sc.Rank = &r
			sc.ScoredTotal = &scoredTotal
		}

		am.Scores = sc
	}

	applyAdminModelMeta(&am, mc, snap.ModelContextWindows[m], snap.ModelMaxOutputTokens[m], snap.ModelCapabilities[m])

	return am
}

func buildAdminActiveRequests(list []policy.ActiveRequestSnapshot) []api.ActiveRequest {
	out := make([]api.ActiveRequest, 0, len(list))
	for _, r := range list {
		upstreamID, _ := config.SplitModelID(r.Model)
		ar := api.ActiveRequest{
			Id:           int64(r.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			User:         r.UserID,
			UserName:     r.UserName,
			Client:       r.ClientID,
			Model:        r.Model,
			Pool:         r.Pool,
			Upstream:     upstreamID,
			StartedAt:    r.StartedAt,
			FirstTokenAt: optional(r.FirstTokenAt),
		}
		if r.StreamedTokens > 0 {
			toks := r.StreamedTokens
			ar.StreamedTokens = &toks
		}
		out = append(out, ar)
	}

	return out
}

func buildAdminQueuedRequests(list []policy.QueuedRequestSnapshot) []api.QueuedRequest {
	out := make([]api.QueuedRequest, 0, len(list))
	for _, q := range list {
		upstreamID, _ := config.SplitModelID(q.Model)
		out = append(out, api.QueuedRequest{
			Id:        int64(q.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			User:      q.UserID,
			UserName:  q.UserName,
			Client:    q.ClientID,
			Model:     q.Model,
			Pool:      q.Pool,
			Upstream:  upstreamID,
			QueuedAt:  q.QueuedAt,
			TimeoutAt: q.TimeoutAt,
			Reason:    api.WaitReason(q.Reason),
		})
	}

	return out
}

func applyAdminModelMeta(
	am *api.Model,
	mc config.ModelConfig,
	discoveredCtx int,
	discoveredMaxOutput int,
	discoveredCaps config.ModelCapabilities,
) {
	if mc.ContextWindow != nil {
		am.ContextWindow = mc.ContextWindow
	} else if discoveredCtx > 0 {
		am.ContextWindow = &discoveredCtx
	}
	if mc.MaxOutputTokens != nil {
		am.MaxOutputTokens = mc.MaxOutputTokens
	} else if discoveredMaxOutput > 0 {
		am.MaxOutputTokens = &discoveredMaxOutput
	}
	caps := mc.Capabilities.MergeDefaults(discoveredCaps)
	if caps.HasAny() {
		am.Capabilities = &api.ModelCapabilities{
			Tools:     caps.Tools,
			Reasoning: caps.Reasoning,
			Vision:    caps.Vision,
		}
	}
}

func apiUpstreamRuntime(m map[string]policy.UpstreamRuntime, upstreamID string) *api.UpstreamRuntime {
	rt, ok := m[upstreamID]
	if !ok {
		return nil
	}
	if rt.Error == "" && rt.MemoryUsedBytes == nil && rt.MemoryLimitBytes == nil {
		return nil
	}

	return &api.UpstreamRuntime{
		MemoryUsedBytes:  rt.MemoryUsedBytes,
		MemoryLimitBytes: rt.MemoryLimitBytes,
		Error:            optional(rt.Error),
	}
}

func apiPoolStatus(g policy.PoolSnapshot) api.PoolStatus {
	gs := api.PoolStatus{
		Id:           g.ID,
		Name:         g.Name,
		TurnDuration: formatCooldown(g.TurnDuration),
		Concurrency: api.Concurrency{
			InFlight: g.TotalActiveInFlight,
			Counted:  g.CountedActiveInFlight,
			Max:      g.MaxConcurrentRequests,

			Streaming:      optional(g.StreamingRequests),
			StreamedTokens: optional(g.StreamedTokens),
		},
	}
	if g.QueueTimeout > 0 {
		gs.QueueTimeout = optional(formatCooldown(g.QueueTimeout))
	}
	if g.CapacityOverridden {
		v := true
		gs.CapacityOverridden = &v
	}
	if g.QueuedRequests > 0 {
		q := g.QueuedRequests
		gs.QueuedRequests = &q
	}

	if len(g.AccessLevels) > 0 {
		levels := make([]api.UserAccessLevel, 0, len(g.AccessLevels))
		for _, al := range g.AccessLevels {
			levels = append(levels, api.UserAccessLevel{
				User:     al.UserID,
				UserName: al.UserName,
				Level:    api.AccessLevel(al.Level),
				Until:    optional(al.Until.UTC()),
			})
		}
		gs.AccessLevels = &levels
	}

	return gs
}

func apiModelRuntime(m map[string]policy.ModelRuntime, modelID string) *api.ModelRuntime {
	mr, ok := m[modelID]
	if !ok || mr.State == "" {
		return nil
	}

	return &api.ModelRuntime{
		State:       api.ModelLoadState(mr.State),
		MemoryBytes: mr.MemoryBytes,
	}
}

// modelCount is absent until the first health check, so a checked upstream serving no models reports 0.
func modelCount(up policy.UpstreamHealth) *int {
	if up.LastCheck.IsZero() {
		return nil
	}

	return &up.ModelCount
}

func apiUser(snap policy.Snapshot, u policy.UserSnapshot) api.User {
	out := api.User{
		Id:              u.ID,
		Name:            u.Name,
		Role:            api.UserRole(u.Role),
		Pools:           make([]api.UserPoolAccess, 0, len(snap.Pools)),
		Clients:         make([]api.Client, 0, len(u.Clients)),
		LastActive:      optional(u.LastActive),
		SessionRequests: u.SessionRequests,
		SessionTokens:   u.SessionTokens,
	}

	if u.Managed {
		out.Managed = new(true)
	}

	for _, p := range snap.Pools {
		access := snap.PoolUserAccess[p.ID][u.ID]
		pa := api.UserPoolAccess{Pool: p.ID, Access: apiAccess(access.State)}
		if access.AvailableAt < 0 {
			pa.Indefinite = new(true)
		} else if access.AvailableAt > 0 {
			pa.AvailableAt = new(time.Unix(access.AvailableAt, 0).UTC())
		}
		out.Pools = append(out.Pools, pa)
	}

	if u.PausePreset != "" {
		out.Pause = &api.Pause{Until: u.PauseUntil, Reason: optional(u.PauseReason)}
	}

	if len(u.ActiveModels) > 0 {
		out.ActiveModels = &u.ActiveModels
	}

	for _, cl := range u.Clients {
		entry := api.Client{Id: cl.ID}
		if cl.Key != nil {
			entry.Key = &api.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			}
		}
		out.Clients = append(out.Clients, entry)
	}

	out.Budgets = mapUserBudgets( //nolint:dupl // the types of the two APIs differ
		u.Budgets,
		func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) api.UserBudget {
			b := api.UserBudget{
				Id:                    bs.ID,
				Label:                 bs.Label,
				WindowSeconds:         bs.WindowSeconds,
				UsedSeconds:           bs.UsedSeconds,
				LimitSeconds:          bs.LimitSeconds,
				Utilization:           bs.Utilization,
				Enforced:              bs.Enforced,
				Exhausted:             bs.Exhausted,
				AvailableAt:           availAt,
				OldestExpires:         oldestExp,
				EstimatedExhaustionAt: estExhaust,
			}
			if len(bs.Releases) > 0 {
				rels := make([]api.BudgetRelease, 0, len(bs.Releases))
				for _, r := range bs.Releases {
					rels = append(rels, api.BudgetRelease{At: time.Unix(r.At, 0).UTC(), Seconds: r.Seconds})
				}
				b.Releases = &rels
			}

			return b
		},
	)

	return out
}

func mapUserBudgets[T any](
	in []policy.BudgetStatus,
	build func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) T,
) *[]T {
	if len(in) == 0 {
		return nil
	}

	out := make([]T, 0, len(in))
	for _, bs := range in {
		var availAt, oldestExp, estExhaust *time.Time
		if bs.AvailableAt > 0 {
			t := time.Unix(bs.AvailableAt, 0).UTC()
			availAt = &t
		}
		if bs.OldestExpires > 0 {
			t := time.Unix(bs.OldestExpires, 0).UTC()
			oldestExp = &t
		}
		if bs.EstimatedExhaustionAt > 0 {
			t := time.Unix(bs.EstimatedExhaustionAt, 0).UTC()
			estExhaust = &t
		}
		out = append(out, build(bs, availAt, oldestExp, estExhaust))
	}

	return &out
}

func apiAccess(state policy.AccessState) api.UserPoolAccessAccess {
	switch state {
	case policy.AccessLow:
		return api.UserPoolAccessAccessLow
	case policy.AccessHigh:
		return api.UserPoolAccessAccessHigh
	case policy.AccessTop:
		return api.UserPoolAccessAccessTop
	case policy.AccessExclusive:
		return api.UserPoolAccessAccessExclusive
	case policy.AccessDeniedExclusive:
		return api.UserPoolAccessAccessWaiting
	case policy.AccessDeniedBlocked, policy.AccessDeniedBlockedIndef:
		return api.UserPoolAccessAccessPaused
	case policy.AccessAllowed:
	}

	return api.UserPoolAccessAccessAllowed
}

func apiActivityEvent(ev activity.Record) api.ActivityEvent {
	kind := api.ModelKind(ev.Kind)
	if kind == "" {
		kind = api.Chat
	}

	e := api.ActivityEvent{
		Id:           int64(ev.ID), //nolint:gosec // sequence counter never reaches 2^63
		At:           ev.At,
		Upstream:     ev.Upstream,
		User:         ev.UserID,
		UserName:     ev.UserName,
		Client:       ev.ClientID,
		Model:        ev.Model,
		Endpoint:     ev.Endpoint,
		Kind:         kind,
		Stream:       ev.Stream,
		Status:       ev.Status,
		Denied:       ev.Denied,
		Reason:       optional(ev.Reason),
		ReasonDetail: optional(ev.ReasonDetail),
	}
	if ev.RuntimeState != "" {
		rs := api.ModelLoadState(ev.RuntimeState)
		e.RuntimeState = &rs
	}
	if ev.Listener != "" {
		l := api.ActivityEventListener(ev.Listener)
		e.Listener = &l
	}

	if ev.Duration > 0 {
		ms := ev.Duration.Milliseconds()
		e.DurationMs = &ms
	}
	if ev.LeaseDuration > 0 && ev.Duration > ev.LeaseDuration {
		ms := (ev.Duration - ev.LeaseDuration).Milliseconds()
		e.QueuedMs = &ms
	}

	if ev.TTFT > 0 {
		ms := ev.TTFT.Milliseconds()
		e.TtftMs = &ms
	}

	if ev.DecodeSeconds > 0 {
		ds := ev.DecodeSeconds
		e.DecodeSeconds = &ds
	}

	if ev.HasUsage || ev.InputTokens > 0 || ev.CacheReadTokens > 0 || ev.OutputTokens > 0 {
		e.InputTokens = optional(ev.InputTokens)
		e.CacheReadTokens = optional(ev.CacheReadTokens)
		e.OutputTokens = optional(ev.OutputTokens)
	}

	return e
}

func (s *Server) buildConfigSummary() api.ConfigSummary {
	cfg := s.engine.Config()

	return BuildConfigSummary(&cfg, cmp.Or(s.meta.Config, &cfg))
}

func optionalList(list []string) *[]string {
	if len(list) == 0 {
		return nil
	}

	return &list
}

func toAPIModelKinds(raw []string) *[]api.ModelKind {
	if len(raw) == 0 {
		return nil
	}
	mk := make([]api.ModelKind, len(raw))
	for i, k := range raw {
		mk[i] = api.ModelKind(k)
	}
	return &mk
}

// BuildConfigSummary returns the config without its secrets. An object which is not in files is managed by kapi.
//
//nolint:funlen // one field after the other
func BuildConfigSummary(cfg, files *config.Config) api.ConfigSummary {
	users := make([]api.ConfigUser, 0, len(cfg.Users))
	for id, u := range cfg.Users {
		_, inFiles := files.Users[id]
		users = append(users, api.ConfigUser{
			Managed:  !inFiles,
			Id:       id,
			Name:     u.Name,
			Role:     api.ConfigUserRole(u.Role),
			Identity: optional(u.Identity),
		})
	}
	slices.SortFunc(users, func(a, b api.ConfigUser) int {
		return strings.Compare(a.Id, b.Id)
	})

	clients := make([]api.ConfigClient, 0, len(cfg.Clients))
	for id, cl := range cfg.Clients {
		clients = append(clients, api.ConfigClient{
			Id:         id,
			User:       cl.User,
			ModelKinds: toAPIModelKinds(cl.ModelKinds),
		})
	}
	slices.SortFunc(clients, func(a, b api.ConfigClient) int {
		return strings.Compare(a.Id, b.Id)
	})

	pools := make([]api.ConfigPool, 0, len(cfg.Pools))
	for _, p := range cfg.ResolvedPools() {
		_, inFiles := files.Pools[p.ID]
		cp := api.ConfigPool{
			Managed:               !inFiles,
			Id:                    p.ID,
			Name:                  p.Name,
			TurnDuration:          formatCooldown(p.TurnDuration),
			MemoryBytes:           optional(int64(p.Memory)),
			MaxConcurrentRequests: p.MaxConcurrentRequests,
			Upstreams:             p.Upstreams,
		}
		if p.QueueTimeout > 0 {
			cp.QueueTimeout = optional(formatCooldown(p.QueueTimeout))
		}
		pools = append(pools, cp)
	}

	upstreams := make([]api.ConfigUpstream, 0, len(cfg.Upstreams))
	for _, nu := range cfg.ResolvedUpstreams() {
		_, inFiles := files.Upstreams[nu.ID]
		upstreams = append(upstreams, api.ConfigUpstream{
			Managed: !inFiles,
			Models:  append([]string{}, nu.Config.Models...),
			DefaultMemberAccess: api.MemberAccess(
				cmp.Or(nu.Config.DefaultMemberAccess, cfg.Policy.DefaultMemberAccess),
			),
			ShortNames:         slices.Contains(cfg.DefaultUpstreams, nu.ID),
			Id:                 nu.ID,
			Name:               nu.Config.Name,
			Type:               nu.Config.Type,
			Pool:               nu.Config.Pool,
			Url:                config.RedactURL(nu.Config.URL),
			HasApiKey:          strings.TrimSpace(nu.Config.APIKey) != "",
			DefaultModelKind:   optional(nu.Config.DefaultModelKind),
			InjectStreamUsage:  *nu.Config.InjectStreamUsage,
			RetryOnStatus:      nu.Config.RetryOnStatus,
			HeaderTimeout:      nu.Config.HeaderTimeout.String(),
			StreamWriteTimeout: nu.Config.StreamWriteTimeout.String(),
		})
	}

	var autoProv *api.ConfigSummaryTrustedAutoProvision
	if cfg.TrustedAutoProvision != "" {
		v := api.ConfigSummaryTrustedAutoProvision(cfg.TrustedAutoProvision)
		autoProv = &v
	}

	var mcpCfg *api.ConfigMCP
	if cfg.MCP.Role != "" {
		mcpCfg = &api.ConfigMCP{Role: api.ConfigMCPRole(cfg.MCP.Role)}
	}

	var budgets *map[string]api.ConfigBudget
	if len(cfg.Policy.Budgets) > 0 {
		bm := make(map[string]api.ConfigBudget, len(cfg.Policy.Budgets))
		for id, b := range cfg.Policy.Budgets {
			_, inFiles := files.Policy.Budgets[id]
			bm[id] = api.ConfigBudget{
				Managed:       !inFiles,
				Window:        b.Window.String(),
				MaxActiveTime: b.MaxActiveTime.String(),
				Enforce:       b.EnforcedFor(config.RoleMember),
			}
		}
		budgets = &bm
	}

	maxKeys := cfg.Policy.MaxUserAPIKeys

	return api.ConfigSummary{
		ProxyListen:          cfg.ProxyListen,
		TrustedProxyListen:   optional(cfg.TrustedProxyListen),
		TrustedHeader:        optional(cfg.TrustedHeader),
		TrustedNameHeader:    optional(cfg.TrustedNameHeader),
		TrustedAutoProvision: autoProv,
		AdminListen:          cfg.AdminListen,
		AdminHosts:           optionalList(cfg.AdminHosts),
		StateFile:            cfg.StateFile,
		Storage: api.ConfigStorage{
			Path:               optional(cfg.Storage.Path),
			Retention:          formatRetention(cfg.Storage.Retention),
			ActivityBufferSize: cfg.Storage.ActivityBufferSize,
		},
		Mcp:                mcpCfg,
		MaxBodyBytes:       cfg.MaxBodyBytes,
		StripModelPrefixes: optionalList(cfg.StripModelPrefixes),
		DefaultUpstreams:   optionalList(cfg.DefaultUpstreams),
		Upstreams:          upstreams,
		Pools:              pools,
		Policy: api.ConfigPolicy{
			DefaultMemberAccess: string(cfg.Policy.DefaultMemberAccess),
			MaxUserApiKeys:      &maxKeys,
			Budgets:             budgets,
		},
		Ui: api.ConfigUI{
			DashboardUrl:     optional(config.RedactURLKeepQuery(cfg.UI.DashboardURL)),
			ProxyUrl:         optional(config.RedactURLKeepQuery(cfg.UI.ProxyURL)),
			ModelUrlTemplate: optional(config.RedactURLKeepQuery(cfg.UI.ModelURLTemplate)),
		},
		Users:                   users,
		Clients:                 clients,
		Models:                  configModels(cfg, files),
		DefaultUpstreamsManaged: len(files.DefaultUpstreams) == 0,
	}
}
