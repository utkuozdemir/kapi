package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/api"
	portalapi "github.com/utkuozdemir/kapi/api/portal"
	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

type portalControlAPI struct {
	s *Server
}

func requirePortalCaller(ctx context.Context) (PortalCaller, error) {
	caller, ok := callerFromContext(ctx)
	if !ok || caller.UserID == "" {
		return PortalCaller{}, &apiError{
			status: http.StatusUnauthorized,
			code:   "unauthorized",
			msg:    "missing authenticated portal caller",
		}
	}

	return caller, nil
}

func (c portalControlAPI) GetMyStatus(
	ctx context.Context, _ portalapi.GetMyStatusRequestObject,
) (portalapi.GetMyStatusResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	return portalapi.GetMyStatus200JSONResponse(c.s.buildMemberStatus(caller)), nil
}

func (c portalControlAPI) ListMyActivity(
	ctx context.Context, req portalapi.ListMyActivityRequestObject,
) (portalapi.ListMyActivityResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	q := activity.Query{
		User:               caller.UserID,
		ScopeSummaryToUser: true,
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

	var page activity.Page
	if c.s.activity != nil {
		page = c.s.activity.QueryContext(ctx, q)
	} else {
		page.Events = []activity.Record{}
	}

	out := portalapi.ActivityPage{
		Total:      page.Total,
		Denied:     page.Denied,
		Matched:    page.Matched,
		Capacity:   0,
		OldestAt:   optional(page.OldestAt),
		NextBefore: optional(int64(page.NextBefore)), //nolint:gosec // monotonic ID fits in int64
		Events:     make([]portalapi.ActivityEvent, 0, len(page.Events)),
	}
	isAdmin := caller.Role == config.RoleAdmin
	for _, rec := range page.Events {
		out.Events = append(out.Events, toPortalActivityEvent(rec, isAdmin))
	}

	return portalapi.ListMyActivity200JSONResponse(out), nil
}

func (c portalControlAPI) GetMyActivity(
	ctx context.Context, req portalapi.GetMyActivityRequestObject,
) (portalapi.GetMyActivityResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if c.s.activity == nil {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	rec, ok := c.s.activity.GetContext(ctx, uint64(req.Id)) //nolint:gosec // schema requires id >= 1
	if !ok || rec.UserID != caller.UserID {
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "activity event not found"}
	}

	return portalapi.GetMyActivity200JSONResponse(toPortalActivityEvent(rec, caller.Role == config.RoleAdmin)), nil
}

func (c portalControlAPI) GetMyUsage(
	ctx context.Context, req portalapi.GetMyUsageRequestObject,
) (portalapi.GetMyUsageResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	var rawRange *api.UsageRange
	if req.Params.Range != nil {
		r := api.UsageRange(*req.Params.Range)
		rawRange = &r
	}
	rangeLabel, span := parseUsageRange(rawRange)
	now := c.s.engine.Now()

	groupBy := activity.GroupByModel
	if req.Params.GroupBy != nil {
		groupBy = activity.UsageGroupBy(*req.Params.GroupBy)
	}

	q := activity.UsageQuery{
		Since:   now.Add(-span),
		Until:   now,
		GroupBy: groupBy,
		User:    caller.UserID,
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
	if req.Params.Stream != nil {
		q.Stream = req.Params.Stream
	}
	if req.Params.TzOffsetMinutes != nil {
		q.TZOffsetMinutes = *req.Params.TzOffsetMinutes
	}

	var rep activity.UsageReport
	if c.s.activity != nil {
		rep = c.s.activity.UsageContext(ctx, q)
	}
	if !rep.OldestAt.IsZero() && rep.Bucket > 0 {
		rep.OldestAt = rep.OldestAt.Truncate(rep.Bucket)
	}

	var out portalapi.UsageReport
	if err = remarshal(toAPIUsageReport(rangeLabel, rep), &out); err != nil {
		return nil, err
	}

	return portalapi.GetMyUsage200JSONResponse(out), nil
}

func (c portalControlAPI) GetPortalSharedUsage(
	ctx context.Context, req portalapi.GetPortalSharedUsageRequestObject,
) (portalapi.GetPortalSharedUsageResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	var rawRange *api.UsageRange
	if req.Params.Range != nil {
		r := api.UsageRange(*req.Params.Range)
		rawRange = &r
	}
	rangeLabel, span := parseUsageRange(rawRange)
	tzOffset := 0
	if req.Params.TzOffsetMinutes != nil {
		tzOffset = *req.Params.TzOffsetMinutes
	}
	modelFilter := c.s.engine.ModelAccessChecker(caller.UserID)
	shared := c.s.buildSharedUsageData(ctx, rangeLabel, span, caller.UserID, tzOffset, modelFilter)

	var out portalapi.SharedUsageReport
	if err = remarshal(shared, &out); err != nil {
		return nil, err
	}

	return portalapi.GetPortalSharedUsage200JSONResponse(out), nil
}

func (c portalControlAPI) CancelMyRequest(
	ctx context.Context, req portalapi.CancelMyRequestRequestObject,
) (portalapi.CancelMyRequestResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if !c.s.engine.CancelUserRequest(caller.UserID, uint64(req.Id)) { //nolint:gosec // schema requires id >= 1
		return nil, &apiError{status: http.StatusNotFound, code: "not_found", msg: "active request not found"}
	}

	return portalapi.CancelMyRequest204Response{}, nil
}

func (c portalControlAPI) CreateMyAPIKey(
	ctx context.Context, req portalapi.CreateMyAPIKeyRequestObject,
) (portalapi.CreateMyAPIKeyResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}
	if req.Body == nil {
		return nil, badRequest("request body is required")
	}

	cl, secret, err := c.s.engine.CreateUserAPIKey(caller.UserID, req.Body.Name)
	if err != nil {
		return nil, err
	}

	return portalapi.CreateMyAPIKey201JSONResponse{
		Client: portalapi.Client{
			Id: cl.ID,
			Key: &portalapi.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			},
		},
		Secret: secret,
	}, nil
}

func (c portalControlAPI) RevokeMyAPIKey(
	ctx context.Context, req portalapi.RevokeMyAPIKeyRequestObject,
) (portalapi.RevokeMyAPIKeyResponseObject, error) {
	caller, err := requirePortalCaller(ctx)
	if err != nil {
		return nil, err
	}

	if err := c.s.engine.RevokeAPIKey(req.Id, caller.UserID); err != nil {
		return nil, err
	}

	return portalapi.RevokeMyAPIKey204Response{}, nil
}

func sanitizePublicProxyURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}

	return trimmed
}

func remarshal(src, dst any) error {
	raw, err := json.Marshal(src)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, dst)
}

func redactActivityReasonDetail(reason, detail string, isAdmin bool) *string {
	if isAdmin {
		return optional(detail)
	}
	switch reason {
	case policy.ReasonModelNotFound, "exclusive",
		"upstream_account_error", "upstream_refused", "upstream_rate_limit", // about the account of the admin
		"model_disabled", "auto_reserve", "reservation": // only in records of older versions
		return nil
	default:
		return optional(detail)
	}
}

func toPortalActivityEvent(rec activity.Record, isAdmin bool) portalapi.ActivityEvent {
	var listener *portalapi.ActivityEventListener
	if rec.Listener != "" {
		l := portalapi.ActivityEventListener(rec.Listener)
		listener = &l
	}

	kind := portalapi.Chat
	if rec.Kind != "" {
		kind = portalapi.ModelKind(rec.Kind)
	}

	ev := portalapi.ActivityEvent{
		Id:           int64(rec.ID), //nolint:gosec // monotonic ID fits in int64
		At:           rec.At,
		Upstream:     rec.Upstream,
		Listener:     listener,
		User:         rec.UserID,
		UserName:     rec.UserName,
		Client:       rec.ClientID,
		Model:        rec.Model,
		Endpoint:     rec.Endpoint,
		Kind:         kind,
		Stream:       rec.Stream,
		Status:       rec.Status,
		Denied:       rec.Denied,
		Reason:       optional(rec.Reason),
		ReasonDetail: redactActivityReasonDetail(rec.Reason, rec.ReasonDetail, isAdmin),
	}
	if !isAdmin && rec.Reason == "model_disabled" {
		ev.Upstream = ""
	}
	if rec.RuntimeState != "" {
		rs := portalapi.ModelLoadState(rec.RuntimeState)
		ev.RuntimeState = &rs
	}
	if rec.Duration > 0 {
		ms := rec.Duration.Milliseconds()
		ev.DurationMs = &ms
	}
	if rec.LeaseDuration > 0 && rec.Duration > rec.LeaseDuration {
		ms := (rec.Duration - rec.LeaseDuration).Milliseconds()
		ev.QueuedMs = &ms
	}
	if rec.TTFT > 0 {
		ms := rec.TTFT.Milliseconds()
		ev.TtftMs = &ms
	}
	if rec.DecodeSeconds > 0 {
		ds := rec.DecodeSeconds
		ev.DecodeSeconds = &ds
	}
	if rec.HasUsage {
		in := rec.InputTokens
		cr := rec.CacheReadTokens
		out := rec.OutputTokens
		ev.InputTokens = &in
		ev.CacheReadTokens = &cr
		ev.OutputTokens = &out
	}

	return ev
}

func (s *Server) buildMemberStatus(caller PortalCaller) portalapi.MemberStatus {
	snap := s.engine.Snapshot()
	allowedModels := s.engine.AllowedModelsForUser(caller.UserID)

	ver := s.meta.Version
	if ver == "" {
		ver = "dev"
	}

	me, meBudgets := buildMemberCaller(snap, caller)
	memberPools := buildMemberPools(
		snap,
		caller.UserID,
		allowedModels,
		me.Role == portalapi.Admin,
		meBudgets,
	)
	myReqs, activeUsers := buildMemberActivitySummary(
		snap.ActiveRequestList, memberPools, caller.UserID, me.Role == portalapi.Admin,
	)
	models := s.buildMemberModels(snap, allowedModels, me.Role == portalapi.Admin)

	announcements := make([]portalapi.Announcement, 0, len(snap.Announcements))
	for _, a := range snap.Announcements {
		announcements = append(announcements, portalapi.Announcement{
			Id: a.ID, Title: a.Title, Text: a.Text, CreatedAt: a.CreatedAt, Until: a.Until,
		})
	}

	maxAPIKeys := s.engine.MaxUserAPIKeys()
	var proxyURL *string
	if maxAPIKeys > 0 || slices.ContainsFunc(me.Clients, func(c portalapi.Client) bool { return c.Key != nil }) {
		proxyURL = optional(sanitizePublicProxyURL(s.meta.ProxyURL))
	}

	return portalapi.MemberStatus{
		Version: ver,
		Now:     snap.Now,
		Me:      me,
		Maintenance: portalapi.Maintenance{
			Enabled: snap.Maintenance,
			Reason:  optional(snap.MaintenanceReason),
		},
		Announcements: announcements,
		Upstreams:     s.buildMemberUpstreams(snap, allowedModels, me.Role == portalapi.Admin),
		Pools:         memberPools,
		MaxApiKeys:    maxAPIKeys,
		ProxyUrl:      proxyURL,
		Models:        models,
		Requests:      myReqs,
		Queue:         memberQueue(snap.QueuedRequests, caller.UserID),
		ActiveUsers:   activeUsers,
	}
}

func upstreamPools(snap policy.Snapshot) map[string]string {
	m := make(map[string]string, len(snap.Upstreams))
	for _, u := range snap.Upstreams {
		m[u.ID] = u.Pool
	}

	return m
}

func upstreamType(snap policy.Snapshot, id string) string {
	for _, u := range snap.Upstreams {
		if u.ID == id {
			return u.Type
		}
	}

	return ""
}

// visibleMemberPools returns the pools in which the caller can use a model. Admins get all pools.
func visibleMemberPools(snap policy.Snapshot, allowedModels map[string]bool, isAdmin bool) []policy.PoolSnapshot {
	poolOf := upstreamPools(snap)
	used := make(map[string]bool)
	for m := range allowedModels {
		upstreamID, _ := config.SplitModelID(m)
		used[poolOf[upstreamID]] = true
	}
	if isAdmin {
		return snap.Pools
	}

	return slices.DeleteFunc(slices.Clone(snap.Pools), func(p policy.PoolSnapshot) bool { return !used[p.ID] })
}

// memberAccessLevel returns the caller's own level, and how many users have a higher one.
func memberAccessLevel(levels []policy.AccessLevelStatus, callerID string) *portalapi.MemberAccessLevel {
	for _, al := range levels {
		if al.UserID == callerID {
			return &portalapi.MemberAccessLevel{
				Level: portalapi.MemberAccessLevelLevel(al.Level),
				Until: optional(al.Until.UTC()),
			}
		}
	}

	return nil
}

// memberQueue returns the waiting requests of the caller. The requests of other users stay hidden.
func memberQueue(list []policy.QueuedRequestSnapshot, callerID string) *[]portalapi.MemberQueuedRequest {
	var out []portalapi.MemberQueuedRequest
	for _, q := range list {
		if q.UserID != callerID {
			continue
		}
		item := portalapi.MemberQueuedRequest{
			Id:        int64(q.ID), //nolint:gosec // request IDs are a counter that never reaches 2^63
			Client:    q.ClientID,
			Model:     q.Model,
			Pool:      q.Pool,
			QueuedAt:  q.QueuedAt,
			TimeoutAt: q.TimeoutAt,
			Reason:    portalapi.MemberQueuedRequestReason(q.Reason),
			BlockedBy: memberBlockedBy(q.Blockers, callerID),
		}
		if !q.GoesFirstAt.IsZero() {
			item.GoesFirstAt = &q.GoesFirstAt
		}
		out = append(out, item)
	}
	if len(out) == 0 {
		return nil
	}

	return &out
}

// memberBlockedBy tells the caller for what their request waits, without the names, the models or the number of the
// other users.
func memberBlockedBy(blockers []policy.Blocker, callerID string) *portalapi.MemberQueuedRequestBlockedBy {
	if len(blockers) == 0 {
		return nil
	}
	for _, state := range []policy.BlockerState{
		policy.BlockerKept, policy.BlockerRunning, policy.BlockerRecent, policy.BlockerNext,
	} {
		if slices.ContainsFunc(blockers, func(b policy.Blocker) bool {
			return b.UserID != callerID && b.State == state
		}) {
			return new(portalapi.MemberQueuedRequestBlockedBy(state))
		}
	}

	return new(portalapi.Own)
}

func applyMemberPoolAccess(
	out *portalapi.MemberPoolStatus,
	g policy.PoolSnapshot,
	state policy.AccessState,
	pauseReason string,
	isAdmin bool,
) {
	switch state {
	case policy.AccessAllowed:
		out.Access = portalapi.MemberPoolStatusAccessAllowed
		out.Available = true
		out.Status = optional("available")
	case policy.AccessLow:
		out.Access = portalapi.MemberPoolStatusAccessLow
		out.Available = true
		out.Status = optional("low")
	case policy.AccessHigh:
		out.Access = portalapi.MemberPoolStatusAccessHigh
		out.Available = true
		out.Status = optional("high")
	case policy.AccessTop:
		out.Access = portalapi.MemberPoolStatusAccessTop
		out.Available = true
		out.Status = optional("top")
	case policy.AccessExclusive:
		out.Access = portalapi.MemberPoolStatusAccessExclusive
		out.Available = true
		out.Status = optional("exclusive")
	case policy.AccessDeniedExclusive:
		out.Access = portalapi.MemberPoolStatusAccessWaiting
		out.Available = false
		out.Status = optional("exclusive_by_other")
		holder := g.AccessLevels[0] // exclusive is the highest level
		if isAdmin {
			out.Holder = optional(holder.UserName)
		}
		out.AvailableAt = optional(holder.Until.UTC())
	case policy.AccessDeniedBlocked, policy.AccessDeniedBlockedIndef:
		out.Access = portalapi.MemberPoolStatusAccessPaused
		out.Available = false
		out.Status = optional("paused")
		out.Reason = optional(pauseReason)
	}
}

func buildMemberPools(
	snap policy.Snapshot,
	callerID string,
	allowedModels map[string]bool,
	isAdmin bool,
	budgets []policy.BudgetStatus,
) []portalapi.MemberPoolStatus {
	var pauseReason string
	for _, u := range snap.Users {
		if u.ID == callerID {
			pauseReason = u.PauseReason
			break
		}
	}

	var exhaustedBudget *policy.BudgetStatus
	for i := range budgets {
		if !budgets[i].Exhausted {
			continue
		}
		if exhaustedBudget == nil || budgets[i].AvailableAt > exhaustedBudget.AvailableAt {
			exhaustedBudget = &budgets[i]
		}
	}

	out := make([]portalapi.MemberPoolStatus, 0, len(snap.Pools))
	for _, g := range visibleMemberPools(snap, allowedModels, isAdmin) {
		item := portalapi.MemberPoolStatus{
			Id:        g.ID,
			Name:      g.Name,
			Access:    portalapi.MemberPoolStatusAccessAllowed,
			Available: true,
			Status:    optional("available"),
			Concurrency: portalapi.Concurrency{
				InFlight: g.TotalActiveInFlight,
				Counted:  g.CountedActiveInFlight,
				Max:      g.MaxConcurrentRequests,

				Streaming:      optional(g.StreamingRequests),
				StreamedTokens: optional(g.StreamedTokens),
			},
		}
		item.AccessLevel = memberAccessLevel(g.AccessLevels, callerID)
		if g.QueuedRequests > 0 {
			q := g.QueuedRequests
			item.QueuedRequests = &q
		}
		applyMemberPoolStatus(&item, snap, g, callerID, pauseReason, exhaustedBudget, isAdmin)
		out = append(out, item)
	}

	return out
}

func buildMemberCaller(
	snap policy.Snapshot,
	caller PortalCaller,
) (portalapi.MemberCaller, []policy.BudgetStatus) {
	var meSnap policy.UserSnapshot
	foundMe := false
	for _, u := range snap.Users {
		if u.ID == caller.UserID {
			meSnap = u
			foundMe = true

			break
		}
	}

	clients := make([]portalapi.Client, 0, len(meSnap.Clients))
	for _, cl := range meSnap.Clients {
		entry := portalapi.Client{
			Id: cl.ID,
		}
		if cl.Key != nil {
			entry.Key = &portalapi.APIKeyMetadata{
				Name:      cl.Key.Name,
				Prefix:    cl.Key.Prefix,
				CreatedAt: cl.Key.CreatedAt,
			}
		}
		clients = append(clients, entry)
	}

	var pause *portalapi.Pause
	if meSnap.PausePreset != "" {
		pause = &portalapi.Pause{
			Until:  meSnap.PauseUntil,
			Reason: optional(meSnap.PauseReason),
		}
	}

	role := portalapi.Member
	if caller.Role == "admin" || (foundMe && meSnap.Role == "admin") {
		role = portalapi.Admin
	}

	me := portalapi.MemberCaller{
		Id:              caller.UserID,
		Name:            caller.UserName,
		Role:            role,
		Client:          caller.ClientID,
		Pause:           pause,
		Clients:         clients,
		SessionRequests: meSnap.SessionRequests,
		SessionTokens:   meSnap.SessionTokens,
	}
	if me.Name == "" && foundMe {
		me.Name = meSnap.Name
	}

	me.Budgets = mapUserBudgets( //nolint:dupl // the types of the two APIs differ
		meSnap.Budgets,
		func(bs policy.BudgetStatus, availAt, oldestExp, estExhaust *time.Time) portalapi.UserBudget {
			b := portalapi.UserBudget{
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
				rels := make([]portalapi.BudgetRelease, 0, len(bs.Releases))
				for _, r := range bs.Releases {
					rels = append(rels, portalapi.BudgetRelease{At: time.Unix(r.At, 0).UTC(), Seconds: r.Seconds})
				}
				b.Releases = &rels
			}

			return b
		},
	)

	return me, meSnap.Budgets
}

// buildMemberActivitySummary returns the running requests of the caller, and the active users in the given pools.
func buildMemberActivitySummary(
	list []policy.ActiveRequestSnapshot, pools []portalapi.MemberPoolStatus, callerID string, isAdmin bool,
) ([]portalapi.ActiveRequest, []string) {
	activeByID := make(map[string]string)
	myReqs := []portalapi.ActiveRequest{}
	for _, r := range list {
		visible := slices.ContainsFunc(pools, func(p portalapi.MemberPoolStatus) bool { return p.Id == r.Pool })
		if visible && r.UserID != "" && r.UserName != "" {
			activeByID[r.UserID] = r.UserName
		}
		if r.UserID == callerID {
			ar := portalapi.ActiveRequest{
				Id:           int64(r.ID), //nolint:gosec // monotonic ID fits in int64
				User:         r.UserID,
				UserName:     r.UserName,
				Client:       r.ClientID,
				Model:        r.Model,
				StartedAt:    r.StartedAt,
				FirstTokenAt: optional(r.FirstTokenAt),
			}
			if r.StreamedTokens > 0 {
				toks := r.StreamedTokens
				ar.StreamedTokens = &toks
			}
			myReqs = append(myReqs, ar)
		}
	}
	userIDs := make([]string, 0, len(activeByID))
	for uid := range activeByID {
		userIDs = append(userIDs, uid)
	}
	slices.Sort(userIDs)

	activeUsers := make([]string, 0, len(userIDs))
	if isAdmin {
		for _, uid := range userIDs {
			activeUsers = append(activeUsers, activeByID[uid])
		}
		slices.Sort(activeUsers)
	} else {
		peerIdx := 1
		for _, uid := range userIDs {
			if uid == callerID {
				activeUsers = append(activeUsers, activeByID[uid])
			} else {
				activeUsers = append(activeUsers, fmt.Sprintf("User #%d", peerIdx))
				peerIdx++
			}
		}
	}

	return myReqs, activeUsers
}

func applyMemberPoolStatus(
	item *portalapi.MemberPoolStatus,
	snap policy.Snapshot,
	g policy.PoolSnapshot,
	callerID, pauseReason string,
	exhaustedBudget *policy.BudgetStatus,
	isAdmin bool,
) {
	if snap.Maintenance {
		item.Access = portalapi.MemberPoolStatusAccessWaiting
		item.Available = false
		item.Status = optional("maintenance")
		item.Reason = optional(snap.MaintenanceReason)
		v := true
		item.Indefinite = &v
		return
	}
	if stMap := snap.PoolUserAccess[g.ID]; stMap != nil {
		applyMemberPoolAccess(item, g, stMap[callerID].State, pauseReason, isAdmin)
	}
	if item.Available && exhaustedBudget != nil {
		item.Available = false
		item.Status = optional("budget_exhausted")
		item.Reason = optional(exhaustedBudget.Label + " exhausted")
		if exhaustedBudget.AvailableAt > 0 {
			t := time.Unix(exhaustedBudget.AvailableAt, 0).UTC()
			item.AvailableAt = &t
		}
	}
}

// buildMemberUpstreams returns the upstreams on which the caller can use a model, without internal URLs and error
// texts. Admins get all upstreams.
func (s *Server) buildMemberUpstreams(
	snap policy.Snapshot, allowedModels map[string]bool, isAdmin bool,
) []portalapi.MemberUpstream {
	counts := make(map[string]int)
	for m := range allowedModels {
		upstreamID, _ := config.SplitModelID(m)
		counts[upstreamID]++
	}

	out := make([]portalapi.MemberUpstream, 0, len(snap.Upstreams))
	for _, u := range snap.Upstreams {
		if counts[u.ID] == 0 && !isAdmin {
			continue
		}
		out = append(out, portalapi.MemberUpstream{
			Id:         u.ID,
			Name:       u.Name,
			Type:       u.Type,
			Pool:       u.Pool,
			Healthy:    u.Healthy,
			CheckedAt:  optional(u.LastCheck),
			ModelCount: counts[u.ID],
			Runtime:    s.memberUpstreamRuntime(snap, u),
		})
	}

	return out
}

// memberUpstreamRuntime leaves out the error of the upstream, because it can contain an internal address.
func (s *Server) memberUpstreamRuntime(
	snap policy.Snapshot, u policy.UpstreamSnapshot,
) *portalapi.MemberUpstreamRuntime {
	rt := snap.UpstreamRuntime[u.ID]
	if rt.Error != "" || rt.MemoryUsedBytes == nil {
		return nil
	}

	return &portalapi.MemberUpstreamRuntime{
		MemoryUsedBytes:  *rt.MemoryUsedBytes,
		MemoryLimitBytes: s.memoryLimit(snap, u),
	}
}

func (s *Server) buildMemberModels(
	snap policy.Snapshot,
	allowedModels map[string]bool,
	isAdmin bool,
) []portalapi.MemberModel {
	poolOf := upstreamPools(snap)
	allowed := slices.DeleteFunc(slices.Clone(snap.DiscoveredModels), func(m string) bool { return !allowedModels[m] })
	details := s.engine.Config().Models
	ranks, scoredTotal := computeOverallRanks(allowed, details)
	models := make([]portalapi.MemberModel, 0, len(allowed))
	for _, m := range allowed {
		models = append(models, s.buildMemberModel(snap, m, details[m], isAdmin, ranks[m], scoredTotal, poolOf))
	}

	return models
}

func (s *Server) buildMemberModel(
	snap policy.Snapshot,
	modelID string,
	mc config.ModelConfig,
	isAdmin bool,
	rank int,
	scoredTotal int,
	poolOf map[string]string,
) portalapi.MemberModel {
	kind := portalapi.Chat
	if mc.Kind != "" {
		kind = portalapi.ModelKind(mc.Kind)
	} else if dk := snap.ModelKinds[modelID]; dk != "" {
		kind = portalapi.ModelKind(dk)
	}

	upstreamID, _ := config.SplitModelID(modelID)
	pm := portalapi.MemberModel{
		Id:        modelID,
		Kind:      &kind,
		ShortName: optional(snap.ModelShortNames[modelID]),
		Upstream:  upstreamID,
		Pool:      poolOf[upstreamID],
		Url:       optional(resolveModelURL(modelID, mc.URL, s.meta.ModelURLTemplate, upstreamType(snap, upstreamID))),
	}
	if isAdmin && !snap.ModelMemberEnabled[modelID] {
		v := true
		pm.AdminOnly = &v
		pm.DisabledSince = optional(snap.ModelMemberChangedAt[modelID])
	}

	tags := make([]string, 0, len(mc.Tags))
	for _, raw := range mc.Tags {
		if t := strings.TrimSpace(raw); t != "" {
			tags = append(tags, t)
		}
	}
	if len(tags) > 0 {
		pm.Tags = &tags
	}

	if mc.Scores.HasAny() {
		ps := &portalapi.ModelScores{
			Overall: mc.Scores.Overall,
			Coding:  mc.Scores.Coding,
			General: mc.Scores.General,
			Source:  optional(strings.TrimSpace(mc.Scores.Source)),
			Url:     optional(strings.TrimSpace(mc.Scores.URL)),
		}
		if rank > 0 && scoredTotal >= 2 {
			ps.Rank = &rank
			ps.ScoredTotal = &scoredTotal
		}
		pm.Scores = ps
	}

	pm.ContextWindow = memberContextWindow(snap, modelID, mc)
	if mc.MaxOutputTokens != nil {
		pm.MaxOutputTokens = mc.MaxOutputTokens
	} else if n := snap.ModelMaxOutputTokens[modelID]; n > 0 {
		pm.MaxOutputTokens = &n
	}
	caps := mc.Capabilities.MergeDefaults(snap.ModelCapabilities[modelID])
	if caps.HasAny() {
		pm.Capabilities = &portalapi.ModelCapabilities{
			Tools:     caps.Tools,
			Reasoning: caps.Reasoning,
			Vision:    caps.Vision,
		}
	}
	if mr, ok := snap.ModelRuntime[modelID]; ok && mr.State != "" {
		pm.Runtime = &portalapi.MemberModelRuntime{
			State:       portalapi.ModelLoadState(mr.State),
			MemoryBytes: mr.MemoryBytes,
		}
	}

	return pm
}

func memberContextWindow(snap policy.Snapshot, modelID string, mc config.ModelConfig) *int {
	if mc.ContextWindow != nil {
		return mc.ContextWindow
	}

	if cw := snap.ModelContextWindows[modelID]; cw > 0 {
		return &cw
	}

	return nil
}
