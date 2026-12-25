package admin

import (
	"context"
	"fmt"
	"time"

	"github.com/utkuozdemir/kapi/api"
	"github.com/utkuozdemir/kapi/internal/activity"
)

func parseUsageRange(raw *api.UsageRange) (api.UsageRange, time.Duration) {
	if raw == nil {
		return api.N7d, 7 * 24 * time.Hour
	}

	switch *raw {
	case api.N6h:
		return api.N6h, 6 * time.Hour
	case api.N24h:
		return api.N24h, 24 * time.Hour
	case api.N30d:
		return api.N30d, 30 * 24 * time.Hour
	case api.N7d:
		return api.N7d, 7 * 24 * time.Hour
	default:
		return api.N7d, 7 * 24 * time.Hour
	}
}

func (c controlAPI) GetUsage(
	_ context.Context, req api.GetUsageRequestObject,
) (api.GetUsageResponseObject, error) {
	rangeLabel, span := parseUsageRange(req.Params.Range)
	now := c.s.engine.Snapshot().Now

	q := activity.UsageQuery{
		Since: now.Add(-span),
		Until: now,
	}
	if req.Params.GroupBy != nil {
		q.GroupBy = activity.UsageGroupBy(*req.Params.GroupBy)
	}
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
	if req.Params.Stream != nil {
		q.Stream = req.Params.Stream
	}
	if req.Params.TzOffsetMinutes != nil {
		q.TZOffsetMinutes = *req.Params.TzOffsetMinutes
	}

	var rep activity.UsageReport
	if c.s.activity != nil {
		rep = c.s.activity.Usage(q)
	}

	return api.GetUsage200JSONResponse(toAPIUsageReport(rangeLabel, rep)), nil
}

func (c controlAPI) GetSharedUsage(
	_ context.Context, req api.GetSharedUsageRequestObject,
) (api.GetSharedUsageResponseObject, error) {
	rangeLabel, span := parseUsageRange(req.Params.Range)
	target := ""
	if req.Params.User != nil {
		target = *req.Params.User
	}
	tzOffset := 0
	if req.Params.TzOffsetMinutes != nil {
		tzOffset = *req.Params.TzOffsetMinutes
	}

	var modelFilter func(string) bool
	if target != "" {
		modelFilter = c.s.engine.ModelAccessChecker(target)
	}

	return api.GetSharedUsage200JSONResponse(
		c.s.buildSharedUsageData(rangeLabel, span, target, tzOffset, modelFilter),
	), nil
}

func (s *Server) buildSharedUsageData(
	rangeLabel api.UsageRange,
	span time.Duration,
	targetUser string,
	tzOffsetMinutes int,
	modelFilter func(string) bool,
) api.SharedUsageReport {
	now := s.engine.Snapshot().Now

	var rep activity.UsageReport
	if s.activity != nil {
		rep = s.activity.Usage(activity.UsageQuery{
			Since:           now.Add(-span),
			Until:           now,
			GroupBy:         activity.GroupByUser,
			TZOffsetMinutes: tzOffsetMinutes,
			ModelFilter:     modelFilter,
		})
	}

	var sharedOldest *time.Time
	if !rep.OldestAt.IsZero() {
		// Round down to the bucket boundary so shared output never reveals a raw request timestamp.
		t := rep.OldestAt.Truncate(rep.Bucket)
		sharedOldest = &t
	}

	var heatmap *[]int64
	if len(rep.Heatmap) > 0 {
		hm := rep.Heatmap
		heatmap = &hm
	}

	out := api.SharedUsageReport{
		Range:         rangeLabel,
		Since:         rep.Since,
		Until:         rep.Until,
		OldestAt:      sharedOldest,
		BucketSeconds: int(rep.Bucket.Seconds()),
		Everyone: api.SharedUsageSummary{
			Requests:        rep.Summary.Requests,
			InputTokens:     rep.Summary.InputTokens,
			CacheReadTokens: rep.Summary.CacheReadTokens,
			OutputTokens:    rep.Summary.OutputTokens,
			TotalTokens:     rep.Summary.TotalTokens,
			CacheHitRate:    rep.Summary.CacheHitRate,
			ActiveSeconds:   rep.Summary.ActiveSeconds,
			AvgDecodeTps:    rep.Summary.AvgDecodeTPS,
			TtftP50Ms:       rep.Summary.TTFTP50Ms,
			TtftP95Ms:       rep.Summary.TTFTP95Ms,
			ActiveUsers:     rep.Summary.ActiveUsers,
			ActiveModels:    rep.Summary.ActiveModels,
		},
		Timeseries:  toAPISharedTimeseries(rep.Timeseries),
		Leaderboard: make([]api.SharedUserEntry, 0, len(rep.Users)),
		Models:      toAPISharedModelUsage(rep.Models),
		Kinds:       toAPIKindUsage(rep.Kinds),
		Heatmap:     heatmap,
	}

	selfRank := 0
	selfShare := 0.0
	for _, u := range rep.Users {
		// Never expose users whose only activity in the window was denied requests.
		if u.Requests == 0 {
			continue
		}

		rank := len(out.Leaderboard) + 1
		isSelf := targetUser != "" && u.UserID == targetUser
		entryUser := fmt.Sprintf("peer_%d", rank)
		entryName := fmt.Sprintf("User #%d", rank)
		var isSelfPtr *bool
		if isSelf {
			entryUser = u.UserID
			entryName = u.UserName
			v := true
			isSelfPtr = &v
			selfRank = rank
			selfShare = u.ActiveShare
		}
		cacheRead := u.CacheReadTokens
		cacheHitRate := u.CacheHitRate

		out.Leaderboard = append(out.Leaderboard, api.SharedUserEntry{
			User:            entryUser,
			UserName:        entryName,
			IsSelf:          isSelfPtr,
			Requests:        u.Requests,
			InputTokens:     u.InputTokens,
			CacheReadTokens: &cacheRead,
			OutputTokens:    u.OutputTokens,
			TotalTokens:     u.TotalTokens,
			CacheHitRate:    &cacheHitRate,
			ActiveSeconds:   u.ActiveSeconds,
			ActiveShare:     u.ActiveShare,
			FavoriteModel:   optional(u.FavoriteModel),
		})
	}

	if targetUser != "" && s.activity != nil {
		if userSnap, ok := s.findUserSnapshot(targetUser); ok {
			selfRep := s.activity.Usage(activity.UsageQuery{
				Since:           rep.Since,
				Until:           rep.Until,
				Bucket:          rep.Bucket,
				GroupBy:         activity.GroupByModel,
				User:            targetUser,
				TZOffsetMinutes: tzOffsetMinutes,
				ModelFilter:     modelFilter,
			})
			out.Self = buildSharedSelfUsage(targetUser, userSnap, selfRep, selfRank, len(out.Leaderboard), selfShare)
		}
	}

	return out
}

func buildSharedSelfUsage(
	userID, userName string,
	selfRep activity.UsageReport,
	rank, peerCount int,
	activeShare float64,
) *api.SharedSelfUsage {
	rejections := make([]api.SharedRejectionEntry, 0, len(selfRep.Denials))
	for _, d := range selfRep.Denials {
		rejections = append(rejections, api.SharedRejectionEntry{
			Code:  d.Reason,
			Count: d.Count,
			Share: d.Share,
		})
	}

	n := len(selfRep.Timeseries.Timestamps)
	reqs := make([]int64, n)
	toks := make([]int64, n)
	for _, s := range selfRep.Timeseries.Series {
		for i := range min(n, len(s.Requests)) {
			reqs[i] += s.Requests[i]
			toks[i] += s.Tokens[i]
		}
	}

	inTok := selfRep.Summary.InputTokens
	cacheTok := selfRep.Summary.CacheReadTokens
	outTok := selfRep.Summary.OutputTokens
	tps := selfRep.Summary.AvgDecodeTPS
	p50 := selfRep.Summary.TTFTP50Ms
	p95 := selfRep.Summary.TTFTP95Ms
	share := activeShare

	self := &api.SharedSelfUsage{
		User:            userID,
		UserName:        userName,
		Requests:        selfRep.Summary.Requests,
		TotalTokens:     selfRep.Summary.TotalTokens,
		CacheHitRate:    selfRep.Summary.CacheHitRate,
		ActiveSeconds:   selfRep.Summary.ActiveSeconds,
		InputTokens:     &inTok,
		CacheReadTokens: &cacheTok,
		OutputTokens:    &outTok,
		AvgDecodeTps:    &tps,
		TtftP50Ms:       &p50,
		TtftP95Ms:       &p95,
		ActiveShare:     &share,
		PeerCount:       &peerCount,
		Timeseries: &api.SharedSelfTimeseries{
			Requests: reqs,
			Tokens:   toks,
		},
		Rejections: rejections,
	}
	if rank > 0 {
		self.Rank = &rank
	}

	return self
}

func (s *Server) findUserSnapshot(id string) (string, bool) {
	for _, u := range s.engine.Snapshot().Users {
		if u.ID == id {
			return u.Name, true
		}
	}

	return "", false
}

func toAPIUsageReport(rangeLabel api.UsageRange, rep activity.UsageReport) api.UsageReport {
	users := make([]api.UserUsage, 0, len(rep.Users))
	for _, u := range rep.Users {
		users = append(users, api.UserUsage{
			User:            u.UserID,
			UserName:        u.UserName,
			Requests:        u.Requests,
			Denied:          u.Denied,
			Errors:          u.Errors,
			InputTokens:     u.InputTokens,
			CacheReadTokens: u.CacheReadTokens,
			OutputTokens:    u.OutputTokens,
			TotalTokens:     u.TotalTokens,
			CacheHitRate:    u.CacheHitRate,
			ActiveSeconds:   u.ActiveSeconds,
			ActiveShare:     u.ActiveShare,
			FavoriteModel:   optional(u.FavoriteModel),
		})
	}

	denials := make([]api.DenialUsage, 0, len(rep.Denials))
	for _, d := range rep.Denials {
		denials = append(denials, api.DenialUsage{
			Reason: d.Reason,
			Count:  d.Count,
			Share:  d.Share,
		})
	}

	clients := toAPIClientUsage(rep.Clients)
	endpoints := toAPIEndpointUsage(rep.Endpoints)
	upstreams := toAPIUpstreamUsage(rep.Upstreams)
	errs := toAPIErrorUsage(rep.Errors)
	var heatmap *[]int64
	if len(rep.Heatmap) > 0 {
		hm := rep.Heatmap
		heatmap = &hm
	}

	streamReqs := rep.Summary.StreamRequests
	summary := api.UsageSummary{
		Requests:          rep.Summary.Requests,
		Denied:            rep.Summary.Denied,
		Errors:            rep.Summary.Errors,
		StreamRequests:    &streamReqs,
		InputTokens:       rep.Summary.InputTokens,
		CacheReadTokens:   rep.Summary.CacheReadTokens,
		OutputTokens:      rep.Summary.OutputTokens,
		TotalTokens:       rep.Summary.TotalTokens,
		CacheHitRate:      rep.Summary.CacheHitRate,
		ActiveSeconds:     rep.Summary.ActiveSeconds,
		AvgDecodeTps:      rep.Summary.AvgDecodeTPS,
		TtftP50Ms:         rep.Summary.TTFTP50Ms,
		TtftP95Ms:         rep.Summary.TTFTP95Ms,
		ActiveUsers:       rep.Summary.ActiveUsers,
		ActiveModels:      rep.Summary.ActiveModels,
		HasPrevWindow:     rep.Summary.HasPrevWindow,
		PrevRequests:      rep.Summary.PrevRequests,
		PrevTotalTokens:   rep.Summary.PrevTotalTokens,
		PrevActiveSeconds: rep.Summary.PrevActiveSeconds,
		PrevCacheHitRate:  rep.Summary.PrevCacheHitRate,
	}
	if rep.Summary.WarmTTFTP50Ms > 0 {
		v := rep.Summary.WarmTTFTP50Ms
		summary.WarmTtftP50Ms = &v
	}
	if rep.Summary.ColdTTFTP50Ms > 0 {
		v := rep.Summary.ColdTTFTP50Ms
		summary.ColdTtftP50Ms = &v
	}
	if rep.Summary.ColdStarts > 0 {
		v := rep.Summary.ColdStarts
		summary.ColdStarts = &v
	}

	return api.UsageReport{
		Range:         rangeLabel,
		Since:         rep.Since,
		Until:         rep.Until,
		OldestAt:      optional(rep.OldestAt),
		BucketSeconds: int(rep.Bucket.Seconds()),
		GroupBy:       api.UsageGroupBy(rep.GroupBy),
		Summary:       summary,
		Timeseries:    toAPIUsageTimeseries(rep.Timeseries),
		Users:         users,
		Models:        toAPIModelUsage(rep.Models),
		Clients:       &clients,
		Endpoints:     &endpoints,
		Upstreams:     &upstreams,
		Kinds:         toAPIKindUsage(rep.Kinds),
		Denials:       denials,
		Errors:        &errs,
		Heatmap:       heatmap,
		Records:       toAPIUsageRecords(rep.Records),
	}
}

func toAPISharedTimeseries(ts activity.UsageTimeseries) api.SharedUsageTimeseries {
	timestamps := ts.Timestamps
	if timestamps == nil {
		timestamps = []time.Time{}
	}

	n := len(timestamps)
	reqs := make([]int64, n)
	toks := make([]int64, n)
	inTok := make([]int64, n)
	outTok := make([]int64, n)
	cacheTok := make([]int64, n)
	for _, s := range ts.Series {
		for i := range min(n, len(s.Requests)) {
			reqs[i] += s.Requests[i]
			toks[i] += s.Tokens[i]
			inTok[i] += s.InputTokens[i]
			outTok[i] += s.OutputTokens[i]
			cacheTok[i] += s.CacheReadTokens[i]
		}
	}

	return api.SharedUsageTimeseries{
		Timestamps:      timestamps,
		Requests:        reqs,
		Tokens:          toks,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CacheReadTokens: cacheTok,
	}
}

func toAPISharedModelUsage(models []activity.ModelUsage) []api.SharedModelUsage {
	out := make([]api.SharedModelUsage, 0, len(models))
	for _, m := range models {
		kind := api.ModelKind(m.Kind)
		if kind == "" {
			kind = api.Chat
		}
		out = append(out, api.SharedModelUsage{
			Model:           m.Model,
			Kind:            kind,
			Requests:        m.Requests,
			InputTokens:     m.InputTokens,
			CacheReadTokens: m.CacheReadTokens,
			OutputTokens:    m.OutputTokens,
			TotalTokens:     m.TotalTokens,
			CacheHitRate:    m.CacheHitRate,
			ActiveSeconds:   m.ActiveSeconds,
			DecodeTps:       m.DecodeTPS,
			TtftP50Ms:       m.TTFTP50Ms,
			TtftP95Ms:       m.TTFTP95Ms,
			StreamSamples:   m.StreamSamples,
		})
	}
	return out
}

func toAPIUsageTimeseries(ts activity.UsageTimeseries) api.UsageTimeseries {
	timestamps := ts.Timestamps
	if timestamps == nil {
		timestamps = []time.Time{}
	}
	inTok := ts.BucketInputTokens
	if inTok == nil {
		inTok = []int64{}
	}
	cacheTok := ts.BucketCacheReadTokens
	if cacheTok == nil {
		cacheTok = []int64{}
	}
	series := make([]api.UsageSeries, 0, len(ts.Series))
	for _, s := range ts.Series {
		series = append(series, api.UsageSeries{
			Key:             s.Key,
			Label:           s.Label,
			Requests:        s.Requests,
			Tokens:          s.Tokens,
			InputTokens:     s.InputTokens,
			OutputTokens:    s.OutputTokens,
			CacheReadTokens: s.CacheReadTokens,
		})
	}
	out := api.UsageTimeseries{
		Timestamps:            timestamps,
		Series:                series,
		BucketInputTokens:     inTok,
		BucketCacheReadTokens: cacheTok,
	}
	if len(ts.BucketDenied) > 0 {
		v := ts.BucketDenied
		out.BucketDenied = &v
	}
	if len(ts.BucketErrors) > 0 {
		v := ts.BucketErrors
		out.BucketErrors = &v
	}
	if len(ts.BucketActiveSeconds) > 0 {
		v := ts.BucketActiveSeconds
		out.BucketActiveSeconds = &v
	}
	if len(ts.BucketTTFTP50Ms) > 0 {
		v := ts.BucketTTFTP50Ms
		out.BucketTtftP50Ms = &v
	}
	if len(ts.BucketDecodeTPS) > 0 {
		v := ts.BucketDecodeTPS
		out.BucketDecodeTps = &v
	}

	return out
}

func toAPIModelUsage(models []activity.ModelUsage) []api.ModelUsage {
	out := make([]api.ModelUsage, 0, len(models))
	for _, m := range models {
		kind := api.ModelKind(m.Kind)
		if kind == "" {
			kind = api.Chat
		}
		mu := api.ModelUsage{
			Model:           m.Model,
			Kind:            kind,
			Upstream:        optional(m.Upstream),
			Requests:        m.Requests,
			Errors:          m.Errors,
			InputTokens:     m.InputTokens,
			CacheReadTokens: m.CacheReadTokens,
			OutputTokens:    m.OutputTokens,
			TotalTokens:     m.TotalTokens,
			CacheHitRate:    m.CacheHitRate,
			ActiveSeconds:   m.ActiveSeconds,
			DecodeTps:       m.DecodeTPS,
			TtftP50Ms:       m.TTFTP50Ms,
			TtftP95Ms:       m.TTFTP95Ms,
			StreamSamples:   m.StreamSamples,
		}
		if m.StreamRequests > 0 {
			v := m.StreamRequests
			mu.StreamRequests = &v
		}
		if m.WarmTTFTP50Ms > 0 {
			v := m.WarmTTFTP50Ms
			mu.WarmTtftP50Ms = &v
		}
		if m.ColdTTFTP50Ms > 0 {
			v := m.ColdTTFTP50Ms
			mu.ColdTtftP50Ms = &v
		}
		if m.ColdStarts > 0 {
			v := m.ColdStarts
			mu.ColdStarts = &v
		}
		if m.InputP50 > 0 {
			v := m.InputP50
			mu.InputP50 = &v
		}
		if m.InputP95 > 0 {
			v := m.InputP95
			mu.InputP95 = &v
		}
		if m.InputMax > 0 {
			v := m.InputMax
			mu.InputMax = &v
		}
		out = append(out, mu)
	}
	return out
}

func toAPIClientUsage(clients []activity.ClientUsage) []api.ClientUsage {
	out := make([]api.ClientUsage, 0, len(clients))
	for _, c := range clients {
		out = append(out, api.ClientUsage{
			Client:          c.ClientID,
			Requests:        c.Requests,
			Denied:          c.Denied,
			Errors:          c.Errors,
			InputTokens:     c.InputTokens,
			CacheReadTokens: c.CacheReadTokens,
			OutputTokens:    c.OutputTokens,
			TotalTokens:     c.TotalTokens,
			CacheHitRate:    c.CacheHitRate,
			ActiveSeconds:   c.ActiveSeconds,
			TtftP50Ms:       c.TTFTP50Ms,
			DecodeTps:       c.DecodeTPS,
			FavoriteModel:   optional(c.FavoriteModel),
			LastUsedAt:      optional(c.LastUsedAt),
		})
	}

	return out
}

func toAPIEndpointUsage(endpoints []activity.EndpointUsage) []api.EndpointUsage {
	out := make([]api.EndpointUsage, 0, len(endpoints))
	for _, ep := range endpoints {
		out = append(out, api.EndpointUsage{
			Endpoint:      ep.Endpoint,
			Requests:      ep.Requests,
			Errors:        ep.Errors,
			TotalTokens:   ep.TotalTokens,
			ActiveSeconds: ep.ActiveSeconds,
		})
	}

	return out
}

func toAPIUpstreamUsage(upstreams []activity.UpstreamUsage) []api.UpstreamUsage {
	out := make([]api.UpstreamUsage, 0, len(upstreams))
	for _, u := range upstreams {
		out = append(out, api.UpstreamUsage{
			Upstream:      u.Upstream,
			Requests:      u.Requests,
			Errors:        u.Errors,
			TotalTokens:   u.TotalTokens,
			ActiveSeconds: u.ActiveSeconds,
			TtftP50Ms:     u.TTFTP50Ms,
			DecodeTps:     u.DecodeTPS,
		})
	}

	return out
}

func toAPIErrorUsage(errs []activity.ErrorUsage) []api.ErrorUsage {
	out := make([]api.ErrorUsage, 0, len(errs))
	for _, e := range errs {
		out = append(out, api.ErrorUsage{
			Reason: e.Reason,
			Status: e.Status,
			Count:  e.Count,
			Share:  e.Share,
		})
	}

	return out
}

func toAPIUsageRecords(rec *activity.UsageRecords) *api.UsageRecords {
	if rec == nil {
		return nil
	}
	out := &api.UsageRecords{
		ActiveDays:        rec.ActiveDays,
		CurrentStreakDays: rec.CurrentStreakDays,
		BusiestWeekday:    rec.BusiestWeekday,
		BusiestHour:       rec.BusiestHour,
	}
	if rec.LongestRequestID > 0 {
		id := int64(rec.LongestRequestID) //nolint:gosec // monotonic ID fits in int64
		dur := rec.LongestDurationMs
		out.LongestRequestId = &id
		out.LongestDurationMs = &dur
	}
	if rec.LargestInputID > 0 {
		id := int64(rec.LargestInputID) //nolint:gosec // monotonic ID fits in int64
		tok := rec.LargestInputTokens
		out.LargestInputId = &id
		out.LargestInputTokens = &tok
	}
	if rec.PeakDecodeID > 0 && rec.PeakDecodeTPS > 0 {
		id := int64(rec.PeakDecodeID) //nolint:gosec // monotonic ID fits in int64
		tps := rec.PeakDecodeTPS
		out.PeakDecodeId = &id
		out.PeakDecodeTps = &tps
	}

	return out
}

func toAPIKindUsage(kinds []activity.KindUsage) []api.KindUsage {
	out := make([]api.KindUsage, 0, len(kinds))
	for _, k := range kinds {
		kind := api.ModelKind(k.Kind)
		if kind == "" {
			kind = api.Chat
		}
		out = append(out, api.KindUsage{
			Kind:          kind,
			Requests:      k.Requests,
			TotalTokens:   k.TotalTokens,
			ActiveSeconds: k.ActiveSeconds,
		})
	}
	return out
}
