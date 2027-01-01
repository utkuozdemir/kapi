package activity

import (
	"context"
	"database/sql"
	"math"
	"slices"
	"strings"
	"time"
)

// UsageGroupBy selects how usage timeseries are grouped.
type UsageGroupBy string

const (
	GroupByUser     UsageGroupBy = "user"
	GroupByModel    UsageGroupBy = "model"
	GroupByClient   UsageGroupBy = "client"
	GroupByKind     UsageGroupBy = "kind"
	GroupByEndpoint UsageGroupBy = "endpoint"
)

const (
	maxTimeseriesGroups = 8
	defaultUsageSpan    = 7 * 24 * time.Hour
	heatmapCells        = 7 * 24
	minTZOffsetMinutes  = -720
	maxTZOffsetMinutes  = 840
)

// UsageQuery describes the window, grouping, and filters for Store.Usage.
type UsageQuery struct {
	Since           time.Time
	Until           time.Time
	Bucket          time.Duration
	GroupBy         UsageGroupBy
	User            string
	Client          string
	Model           string
	Kind            Kind
	Endpoint        string
	Stream          *bool
	TZOffsetMinutes int
	ModelFilter     func(model string) bool
}

// UsageReport holds aggregated usage, performance, and denial analytics for a time window.
type UsageReport struct {
	Since      time.Time
	Until      time.Time
	OldestAt   time.Time
	Bucket     time.Duration
	GroupBy    UsageGroupBy
	Summary    UsageSummary
	Timeseries UsageTimeseries
	Users      []UserUsage
	Models     []ModelUsage
	Clients    []ClientUsage
	Endpoints  []EndpointUsage
	Upstreams  []UpstreamUsage
	Kinds      []KindUsage
	Denials    []DenialUsage
	Errors     []ErrorUsage
	Heatmap    []int64
	Records    *UsageRecords
}

// UsageSummary holds headline KPI totals and prior-window comparisons.
type UsageSummary struct {
	Requests          int64
	Denied            int64
	Errors            int64
	StreamRequests    int64
	InputTokens       int64
	CacheReadTokens   int64
	OutputTokens      int64
	TotalTokens       int64
	CacheHitRate      float64
	ActiveSeconds     float64
	AvgDecodeTPS      float64
	TTFTP50Ms         float64
	TTFTP95Ms         float64
	WarmTTFTP50Ms     float64
	ColdTTFTP50Ms     float64
	ColdStarts        int64
	ActiveUsers       int
	ActiveModels      int
	HasPrevWindow     bool
	PrevRequests      int64
	PrevTotalTokens   int64
	PrevActiveSeconds float64
	PrevCacheHitRate  float64
}

// UsageTimeseries holds gap-filled bucketed series aligned to Timestamps.
type UsageTimeseries struct {
	Timestamps            []time.Time
	Series                []UsageSeries
	BucketInputTokens     []int64
	BucketCacheReadTokens []int64
	BucketDenied          []int64
	BucketErrors          []int64
	BucketActiveSeconds   []float64
	BucketTTFTP50Ms       []float64
	BucketDecodeTPS       []float64
}

// UsageSeries holds per-bucket counts for one group key.
type UsageSeries struct {
	Key             string
	Label           string
	Requests        []int64
	Tokens          []int64
	InputTokens     []int64
	OutputTokens    []int64
	CacheReadTokens []int64
}

// UserUsage holds aggregated usage for one User.
type UserUsage struct {
	UserID          string
	UserName        string
	Requests        int64
	Denied          int64
	Errors          int64
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	TotalTokens     int64
	CacheHitRate    float64
	ActiveSeconds   float64
	ActiveShare     float64
	FavoriteModel   string
}

// ModelUsage holds aggregated usage and speed/latency percentiles for one Model.
type ModelUsage struct {
	Model           string
	Kind            Kind
	Upstream        string
	Requests        int64
	Errors          int64
	StreamRequests  int64
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	TotalTokens     int64
	CacheHitRate    float64
	ActiveSeconds   float64
	DecodeTPS       float64
	TTFTP50Ms       float64
	TTFTP95Ms       float64
	WarmTTFTP50Ms   float64
	ColdTTFTP50Ms   float64
	ColdStarts      int64
	InputP50        int64
	InputP95        int64
	InputMax        int64
	StreamSamples   int
}

// KindUsage holds aggregated usage for one workload kind.
type KindUsage struct {
	Kind          Kind
	Requests      int64
	TotalTokens   int64
	ActiveSeconds float64
}

// DenialUsage holds counts and share for one policy denial reason.
type DenialUsage struct {
	Reason string
	Count  int64
	Share  float64
}

// Usage computes aggregated analytics for the requested window and filters.
func (s *Store) Usage(q UsageQuery) UsageReport {
	return s.UsageContext(context.Background(), q)
}

// UsageContext computes aggregated analytics for the requested window and filters, respecting ctx cancellation.
func (s *Store) UsageContext(ctx context.Context, q UsageQuery) UsageReport {
	if err := s.FlushContext(ctx); err != nil && ctx.Err() != nil {
		return UsageReport{}
	}

	until := q.Until.UTC()
	if until.IsZero() {
		until = s.now().UTC()
	}

	since := q.Since.UTC()
	if since.IsZero() || !since.Before(until) {
		since = until.Add(-defaultUsageSpan)
	}

	groupBy := q.GroupBy
	switch groupBy {
	case GroupByUser, GroupByModel, GroupByClient, GroupByKind, GroupByEndpoint:
	default:
		groupBy = GroupByUser
	}

	tzOffset := max(minTZOffsetMinutes, min(q.TZOffsetMinutes, maxTZOffsetMinutes))

	bucket := q.Bucket
	if bucket <= 0 {
		bucket = chooseBucket(until.Sub(since))
	}

	// Align bucket grid covering [since, until].
	startAligned := truncateLocal(since, bucket, tzOffset)
	endAligned := truncateLocal(until, bucket, tzOffset)
	numBuckets := max(1, int(endAligned.Sub(startAligned)/bucket)+1)

	// Cap runaway bucket counts if a caller requests a huge span with a tiny bucket.
	const maxBuckets = 120
	if numBuckets > maxBuckets {
		bucket = max(time.Second, until.Sub(since)/(maxBuckets-1))
		startAligned = truncateLocal(since, bucket, tzOffset)
		endAligned = truncateLocal(until, bucket, tzOffset)
		numBuckets = max(1, int(endAligned.Sub(startAligned)/bucket)+1)
	}

	timestamps := make([]time.Time, numBuckets)
	for i := range numBuckets {
		timestamps[i] = startAligned.Add(time.Duration(i) * bucket)
	}

	report := UsageReport{
		Since:   since,
		Until:   until,
		Bucket:  bucket,
		GroupBy: groupBy,
		Timeseries: UsageTimeseries{
			Timestamps:            timestamps,
			Series:                []UsageSeries{},
			BucketInputTokens:     make([]int64, numBuckets),
			BucketCacheReadTokens: make([]int64, numBuckets),
			BucketDenied:          make([]int64, numBuckets),
			BucketErrors:          make([]int64, numBuckets),
			BucketActiveSeconds:   make([]float64, numBuckets),
			BucketTTFTP50Ms:       make([]float64, numBuckets),
			BucketDecodeTPS:       make([]float64, numBuckets),
		},
		Users:     []UserUsage{},
		Models:    []ModelUsage{},
		Clients:   []ClientUsage{},
		Endpoints: []EndpointUsage{},
		Upstreams: []UpstreamUsage{},
		Kinds:     []KindUsage{},
		Denials:   []DenialUsage{},
		Errors:    []ErrorUsage{},
		Heatmap:   make([]int64, heatmapCells),
	}

	var oldestNs sql.NullInt64
	if err := s.readDB.QueryRowContext(ctx, `SELECT MIN(at_unix_ns) FROM request_events`).Scan(&oldestNs); err != nil {
		if ctx.Err() == nil {
			s.reportError("usage_oldest_query", err)
		}
	} else if oldestNs.Valid {
		report.OldestAt = time.Unix(0, oldestNs.Int64).UTC()
	}

	bucketNs := bucket.Nanoseconds()
	if bucketNs <= 0 {
		bucketNs = int64(time.Hour)
	}

	acc := &usageAccumulator{
		groups:          map[string]*groupAccum{},
		users:           map[string]*userAccum{},
		models:          map[string]*modelAccum{},
		clients:         map[string]*clientAccum{},
		endpoints:       map[string]*EndpointUsage{},
		upstreams:       map[string]*upstreamAccum{},
		kinds:           map[Kind]*KindUsage{},
		denials:         map[string]int64{},
		errors:          map[errorKey]int64{},
		bucketTTFTMs:    make([][]float64, numBuckets),
		bucketStreamOut: make([]int64, numBuckets),
		bucketStreamSec: make([]float64, numBuckets),
		heatmapSecs:     make([]float64, heatmapCells),
		activeDaySet:    map[int64]struct{}{},
		startNs:         startAligned.UnixNano(),
		bucketNs:        bucketNs,
		numBuckets:      numBuckets,
		groupBy:         groupBy,
		tzOffsetNs:      int64(tzOffset) * int64(time.Minute),
		untilNs:         until.UnixNano(),
	}

	hasRows := s.scanUsageEvents(ctx, since, until, q, func(r usageRow) {
		acc.recordRow(&report, r)
	})
	if hasRows {
		acc.finalize(&report)
	}

	// Only compute prior-window deltas when retained history covers the start of the prior window.
	span := until.Sub(since)
	prevSince := since.Add(-span)
	if q.ModelFilter == nil && !report.OldestAt.IsZero() && !report.OldestAt.After(prevSince) {
		prevSummary := s.loadPrevSummary(ctx, prevSince, since, q)
		report.Summary.HasPrevWindow = true
		report.Summary.PrevRequests = prevSummary.requests
		report.Summary.PrevTotalTokens = prevSummary.totalTokens
		report.Summary.PrevActiveSeconds = prevSummary.activeSeconds
		report.Summary.PrevCacheHitRate = prevSummary.cacheHitRate
	}

	return report
}

func chooseBucket(span time.Duration) time.Duration {
	switch {
	case span <= 12*time.Hour:
		return 15 * time.Minute
	case span <= 48*time.Hour:
		return time.Hour
	case span <= 7*24*time.Hour:
		return 6 * time.Hour
	default:
		return 24 * time.Hour
	}
}

type usageRow struct {
	id              uint64
	atNs            int64
	upstream        string
	userID          string
	userName        string
	clientID        string
	model           string
	endpoint        string
	kind            Kind
	stream          bool
	status          int
	denied          bool
	reason          string
	runtimeState    string
	durationNs      int64 // without the time in the queue
	ttftNs          int64
	decodeSeconds   float64
	inputTokens     int64
	cacheReadTokens int64
	outputTokens    int64
}

func buildUsageWhere(since, until time.Time, q UsageQuery, includeUntilExclusive bool) (string, []any) {
	clauses := []string{"at_unix_ns >= ?"}
	args := []any{since.UTC().UnixNano()}

	if includeUntilExclusive {
		clauses = append(clauses, "at_unix_ns < ?")
	} else {
		clauses = append(clauses, "at_unix_ns <= ?")
	}
	args = append(args, until.UTC().UnixNano())

	if q.User != "" {
		clauses = append(clauses, "user_id = ?")
		args = append(args, q.User)
	}
	if q.Client != "" {
		clauses = append(clauses, "client_id = ?")
		args = append(args, q.Client)
	}
	if q.Model != "" {
		clauses = append(clauses, "model = ?")
		args = append(args, q.Model)
	}
	if q.Kind != "" {
		clauses = append(clauses, "kind = ?")
		args = append(args, string(q.Kind))
	}
	if q.Endpoint != "" {
		clauses = append(clauses, "endpoint = ?")
		args = append(args, q.Endpoint)
	}
	if q.Stream != nil {
		clauses = append(clauses, "stream = ?")
		args = append(args, boolToInt(*q.Stream))
	}

	return " WHERE " + strings.Join(clauses, " AND "), args
}

func (s *Store) scanUsageEvents(
	ctx context.Context,
	since, until time.Time,
	q UsageQuery,
	fn func(usageRow),
) bool {
	where, args := buildUsageWhere(since, until, q, false)
	//nolint:gosec // predicates are constant strings, all values are bound parameters
	query := `SELECT id, at_unix_ns, upstream, user_id, user_name, client_id, model, endpoint, kind, stream, status, denied, reason, runtime_state,
		CASE WHEN lease_duration_ns > 0 THEN lease_duration_ns ELSE duration_ns END, ttft_ns, decode_seconds, input_tokens, cache_read_tokens, output_tokens
		FROM request_events` + where

	rows, err := s.readDB.QueryContext(ctx, query, args...)
	if err != nil {
		if ctx.Err() == nil {
			s.reportError("usage_query", err)
		}
		return false
	}
	defer func() { _ = rows.Close() }()

	saw := false
	for rows.Next() {
		var (
			r         usageRow
			kindStr   string
			streamInt int
			deniedInt int
		)
		if scanErr := rows.Scan(
			&r.id,
			&r.atNs,
			&r.upstream,
			&r.userID,
			&r.userName,
			&r.clientID,
			&r.model,
			&r.endpoint,
			&kindStr,
			&streamInt,
			&r.status,
			&deniedInt,
			&r.reason,
			&r.runtimeState,
			&r.durationNs,
			&r.ttftNs,
			&r.decodeSeconds,
			&r.inputTokens,
			&r.cacheReadTokens,
			&r.outputTokens,
		); scanErr != nil {
			if ctx.Err() == nil {
				s.reportError("usage_query", scanErr)
			}
			return saw
		}
		if q.ModelFilter != nil && r.model != "" && !q.ModelFilter(r.model) {
			continue
		}
		r.kind = Kind(kindStr)
		r.stream = streamInt != 0
		r.denied = deniedInt != 0
		saw = true
		fn(r)
	}

	if err = rows.Err(); err != nil && ctx.Err() == nil {
		s.reportError("usage_query", err)
	}

	return saw
}

type prevSummaryStats struct {
	requests      int64
	totalTokens   int64
	activeSeconds float64
	cacheHitRate  float64
}

func (s *Store) loadPrevSummary(ctx context.Context, since, until time.Time, q UsageQuery) prevSummaryStats {
	where, args := buildUsageWhere(since, until, q, true)
	query := `SELECT
		COALESCE(SUM(CASE WHEN denied = 0 THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN denied = 0 THEN input_tokens + output_tokens ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN denied = 0 THEN CASE WHEN lease_duration_ns > 0 THEN lease_duration_ns ELSE duration_ns END ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN denied = 0 THEN input_tokens ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN denied = 0 THEN cache_read_tokens ELSE 0 END), 0)
		FROM request_events` + where

	var (
		reqs      int64
		totalToks int64
		durNs     int64
		inToks    int64
		cacheToks int64
	)
	err := s.readDB.QueryRowContext(ctx, query, args...).Scan(&reqs, &totalToks, &durNs, &inToks, &cacheToks)
	if err != nil {
		if ctx.Err() == nil {
			s.reportError("usage_prev_query", err)
		}
		return prevSummaryStats{}
	}

	return prevSummaryStats{
		requests:      reqs,
		totalTokens:   totalToks,
		activeSeconds: float64(durNs) / float64(time.Second),
		cacheHitRate:  safeRatio(float64(cacheToks), float64(inToks)),
	}
}

type groupAccum struct {
	key    string
	label  string
	total  int64
	series UsageSeries
}

type userAccum struct {
	u            UserUsage
	nameAtNs     int64
	modelCounts  map[string]int64
	modelFavName string
	modelFavCnt  int64
}

type modelAccum struct {
	m          ModelUsage
	streamOut  int64
	streamSecs float64
	ttftMs     []float64
	warmTTFTMs []float64
	coldTTFTMs []float64
	inputs     []float64
}

type usageAccumulator struct {
	groups          map[string]*groupAccum
	users           map[string]*userAccum
	models          map[string]*modelAccum
	clients         map[string]*clientAccum
	endpoints       map[string]*EndpointUsage
	upstreams       map[string]*upstreamAccum
	kinds           map[Kind]*KindUsage
	denials         map[string]int64
	errors          map[errorKey]int64
	totalStreamOut  int64
	totalStreamSecs float64
	allTTFTMs       []float64
	warmTTFTMs      []float64
	coldTTFTMs      []float64
	totalActiveSecs float64
	bucketTTFTMs    [][]float64
	bucketStreamOut []int64
	bucketStreamSec []float64
	heatmapSecs     []float64
	activeDaySet    map[int64]struct{}
	records         recordsAccum
	startNs         int64
	bucketNs        int64
	numBuckets      int
	groupBy         UsageGroupBy
	tzOffsetNs      int64
	untilNs         int64
}

func (a *usageAccumulator) recordDenied(report *UsageReport, ua *userAccum, r usageRow) {
	report.Summary.Denied++
	ua.u.Denied++
	bIdx := max(0, min(int((r.atNs-a.startNs)/a.bucketNs), a.numBuckets-1))
	report.Timeseries.BucketDenied[bIdx]++
	reason := r.reason
	if reason == "" {
		reason = "denied"
	}
	a.denials[reason]++
	if r.clientID != "" {
		ca := ensureClientAccum(a.clients, r.clientID)
		ca.c.Denied++
		if r.atNs > ca.lastNs {
			ca.lastNs = r.atNs
		}
	}
}

func (a *usageAccumulator) recordBucket(r usageRow, inTok, cacheTok, outTok, totTok int64) int {
	bIdx := max(0, min(int((r.atNs-a.startNs)/a.bucketNs), a.numBuckets-1))
	gKey, gLabel := groupKeyLabel(a.groupBy, r)
	ga, ok := a.groups[gKey]
	if !ok {
		ga = &groupAccum{
			key:   gKey,
			label: gLabel,
			series: UsageSeries{
				Key:             gKey,
				Label:           gLabel,
				Requests:        make([]int64, a.numBuckets),
				Tokens:          make([]int64, a.numBuckets),
				InputTokens:     make([]int64, a.numBuckets),
				OutputTokens:    make([]int64, a.numBuckets),
				CacheReadTokens: make([]int64, a.numBuckets),
			},
		}
		a.groups[gKey] = ga
	}
	ga.total += totTok
	ga.series.Requests[bIdx]++
	ga.series.Tokens[bIdx] += totTok
	ga.series.InputTokens[bIdx] += inTok
	ga.series.OutputTokens[bIdx] += outTok
	ga.series.CacheReadTokens[bIdx] += cacheTok

	return bIdx
}

func (a *usageAccumulator) recordModel(
	r usageRow,
	bIdx int,
	isErr bool,
	inTok, cacheTok, outTok, totTok int64,
	durSec float64,
) {
	if r.model == "" {
		return
	}
	ma := ensureModelAccum(a.models, r.model, r.kind, r.upstream)
	ma.m.Requests++
	if isErr {
		ma.m.Errors++
	}
	ma.m.InputTokens += inTok
	ma.m.CacheReadTokens += cacheTok
	ma.m.OutputTokens += outTok
	ma.m.TotalTokens += totTok
	ma.m.ActiveSeconds += durSec
	if inTok > 0 {
		ma.inputs = append(ma.inputs, float64(inTok))
		if inTok > ma.m.InputMax {
			ma.m.InputMax = inTok
		}
	}
	if r.runtimeState == "unloaded" {
		ma.m.ColdStarts++
	}
	if !r.stream {
		return
	}
	ma.m.StreamRequests++
	a.recordStreamTimings(ma, r, bIdx, outTok)
}

func (a *usageAccumulator) recordStreamTimings(ma *modelAccum, r usageRow, bIdx int, outTok int64) {
	if r.ttftNs > 0 {
		ms := float64(r.ttftNs) / float64(time.Millisecond)
		ma.ttftMs = append(ma.ttftMs, ms)
		a.allTTFTMs = append(a.allTTFTMs, ms)
		a.bucketTTFTMs[bIdx] = append(a.bucketTTFTMs[bIdx], ms)
		switch r.runtimeState {
		case "loaded":
			ma.warmTTFTMs = append(ma.warmTTFTMs, ms)
			a.warmTTFTMs = append(a.warmTTFTMs, ms)
		case "unloaded":
			ma.coldTTFTMs = append(ma.coldTTFTMs, ms)
			a.coldTTFTMs = append(a.coldTTFTMs, ms)
		}
	}
	if r.decodeSeconds > 0 && !math.IsNaN(r.decodeSeconds) && !math.IsInf(r.decodeSeconds, 0) && outTok > 0 {
		ma.streamOut += outTok
		ma.streamSecs += r.decodeSeconds
		a.totalStreamOut += outTok
		a.totalStreamSecs += r.decodeSeconds
		a.bucketStreamOut[bIdx] += outTok
		a.bucketStreamSec[bIdx] += r.decodeSeconds
	}
}

func (a *usageAccumulator) recordRow(report *UsageReport, r usageRow) {
	ua := ensureUserAccum(a.users, r)
	if r.denied {
		a.recordDenied(report, ua, r)
		return
	}

	durSec := max(0.0, float64(r.durationNs)/float64(time.Second))
	isErr := r.status < 200 || r.status >= 400
	inTok := max(int64(0), r.inputTokens)
	cacheTok := max(int64(0), r.cacheReadTokens)
	outTok := max(int64(0), r.outputTokens)
	totTok := inTok + outTok

	report.Summary.Requests++
	if r.stream {
		report.Summary.StreamRequests++
	}
	if r.runtimeState == "unloaded" {
		report.Summary.ColdStarts++
	}
	if isErr {
		report.Summary.Errors++
	}
	report.Summary.InputTokens += inTok
	report.Summary.CacheReadTokens += cacheTok
	report.Summary.OutputTokens += outTok
	report.Summary.TotalTokens += totTok
	a.totalActiveSecs += durSec

	bIdx := a.recordBucket(r, inTok, cacheTok, outTok, totTok)
	report.Timeseries.BucketInputTokens[bIdx] += inTok
	report.Timeseries.BucketCacheReadTokens[bIdx] += cacheTok
	report.Timeseries.BucketActiveSeconds[bIdx] += durSec
	if isErr {
		report.Timeseries.BucketErrors[bIdx]++
		a.recordError(r)
	}

	ua.u.Requests++
	if isErr {
		ua.u.Errors++
	}
	ua.u.InputTokens += inTok
	ua.u.CacheReadTokens += cacheTok
	ua.u.OutputTokens += outTok
	ua.u.TotalTokens += totTok
	ua.u.ActiveSeconds += durSec
	if r.model != "" {
		cnt := ua.modelCounts[r.model] + 1
		ua.modelCounts[r.model] = cnt
		if cnt > ua.modelFavCnt || (cnt == ua.modelFavCnt && r.model < ua.modelFavName) {
			ua.modelFavCnt = cnt
			ua.modelFavName = r.model
		}
	}

	a.recordModel(r, bIdx, isErr, inTok, cacheTok, outTok, totTok, durSec)
	a.recordExtraDimensions(r, isErr, inTok, cacheTok, outTok, totTok, durSec)

	k := r.kind
	if k == "" {
		k = KindChat
	}
	ka, ok := a.kinds[k]
	if !ok {
		ka = &KindUsage{Kind: k}
		a.kinds[k] = ka
	}
	ka.Requests++
	ka.TotalTokens += totTok
	ka.ActiveSeconds += durSec
}

func (a *usageAccumulator) finalize(report *UsageReport) {
	report.Summary.ActiveSeconds = cleanFloat(a.totalActiveSecs)
	report.Summary.CacheHitRate = clamp01(
		safeRatio(float64(report.Summary.CacheReadTokens), float64(report.Summary.InputTokens)),
	)
	report.Summary.AvgDecodeTPS = cleanFloat(safeRatio(float64(a.totalStreamOut), a.totalStreamSecs))
	if len(a.allTTFTMs) > 0 {
		slices.Sort(a.allTTFTMs)
		report.Summary.TTFTP50Ms = cleanFloat(percentile(a.allTTFTMs, 0.50))
		report.Summary.TTFTP95Ms = cleanFloat(percentile(a.allTTFTMs, 0.95))
	}
	if len(a.warmTTFTMs) > 0 {
		slices.Sort(a.warmTTFTMs)
		report.Summary.WarmTTFTP50Ms = cleanFloat(percentile(a.warmTTFTMs, 0.50))
	}
	if len(a.coldTTFTMs) > 0 {
		slices.Sort(a.coldTTFTMs)
		report.Summary.ColdTTFTP50Ms = cleanFloat(percentile(a.coldTTFTMs, 0.50))
	}

	a.finalizeBucketPerf(&report.Timeseries)
	if a.groupBy == GroupByUser {
		for id, ua := range a.users {
			if ga, ok := a.groups[id]; ok {
				ga.label, ga.series.Label = ua.u.UserName, ua.u.UserName
			}
		}
	}
	report.Timeseries.Series = finalizeSeries(a.groups, a.numBuckets)
	report.Users = finalizeUsers(a.users, a.totalActiveSecs)
	report.Models = finalizeModels(a.models)
	report.Clients = finalizeClients(a.clients)
	report.Endpoints = finalizeEndpoints(a.endpoints)
	report.Upstreams = finalizeUpstreams(a.upstreams)
	report.Kinds = finalizeKinds(a.kinds)
	report.Denials = finalizeDenials(a.denials, report.Summary.Denied)
	report.Errors = finalizeErrors(a.errors, report.Summary.Errors)
	report.Heatmap = finalizeHeatmap(a.heatmapSecs)
	report.Records = a.finalizeRecords()

	for _, u := range report.Users {
		if u.Requests > 0 {
			report.Summary.ActiveUsers++
		}
	}
	report.Summary.ActiveModels = len(report.Models)
}

// ensureUserAccum shows a renamed user with the name of their latest request.
func ensureUserAccum(users map[string]*userAccum, r usageRow) *userAccum {
	ua, ok := users[r.userID]
	if !ok {
		ua = &userAccum{
			u:           UserUsage{UserID: r.userID, UserName: r.userID},
			modelCounts: map[string]int64{},
		}
		users[r.userID] = ua
	}
	if r.userName != "" && r.atNs >= ua.nameAtNs {
		ua.u.UserName = r.userName
		ua.nameAtNs = r.atNs
	}

	return ua
}

func ensureModelAccum(models map[string]*modelAccum, model string, kind Kind, upstream string) *modelAccum {
	ma, ok := models[model]
	if !ok {
		if kind == "" {
			kind = KindChat
		}
		ma = &modelAccum{
			m: ModelUsage{Model: model, Kind: kind, Upstream: upstream},
		}
		models[model] = ma
	}
	return ma
}

func groupKeyLabel(groupBy UsageGroupBy, r usageRow) (string, string) {
	switch groupBy {
	case GroupByModel:
		k := r.model
		if k == "" {
			k = "unknown"
		}
		return k, k
	case GroupByClient:
		k := r.clientID
		if k == "" {
			k = "unknown"
		}
		return k, k
	case GroupByKind:
		k := string(r.kind)
		if k == "" {
			k = string(KindChat)
		}
		return k, k
	case GroupByEndpoint:
		k := r.endpoint
		if k == "" {
			k = "unknown"
		}
		return k, k
	case GroupByUser:
		label := r.userName
		if label == "" {
			label = r.userID
		}
		if label == "" {
			label = "unknown"
		}
		key := r.userID
		if key == "" {
			key = "unknown"
		}
		return key, label
	default:
		return r.userID, r.userName
	}
}

func finalizeSeries(groups map[string]*groupAccum, numBuckets int) []UsageSeries {
	list := make([]*groupAccum, 0, len(groups))
	for _, g := range groups {
		list = append(list, g)
	}
	slices.SortFunc(list, func(a, b *groupAccum) int {
		if a.total != b.total {
			if a.total > b.total {
				return -1
			}
			return 1
		}
		return strings.Compare(a.key, b.key)
	})

	if len(list) <= maxTimeseriesGroups {
		out := make([]UsageSeries, len(list))
		for i, g := range list {
			out[i] = g.series
		}
		return out
	}

	out := make([]UsageSeries, 0, maxTimeseriesGroups+1)
	for _, g := range list[:maxTimeseriesGroups] {
		out = append(out, g.series)
	}

	other := UsageSeries{
		Key:             "other",
		Label:           "Other",
		Requests:        make([]int64, numBuckets),
		Tokens:          make([]int64, numBuckets),
		InputTokens:     make([]int64, numBuckets),
		OutputTokens:    make([]int64, numBuckets),
		CacheReadTokens: make([]int64, numBuckets),
	}
	for _, g := range list[maxTimeseriesGroups:] {
		for i := range numBuckets {
			other.Requests[i] += g.series.Requests[i]
			other.Tokens[i] += g.series.Tokens[i]
			other.InputTokens[i] += g.series.InputTokens[i]
			other.OutputTokens[i] += g.series.OutputTokens[i]
			other.CacheReadTokens[i] += g.series.CacheReadTokens[i]
		}
	}
	out = append(out, other)

	return out
}

func finalizeUsers(users map[string]*userAccum, totalActiveSecs float64) []UserUsage {
	out := make([]UserUsage, 0, len(users))
	for _, ua := range users {
		ua.u.CacheHitRate = clamp01(safeRatio(float64(ua.u.CacheReadTokens), float64(ua.u.InputTokens)))
		ua.u.ActiveSeconds = cleanFloat(ua.u.ActiveSeconds)
		ua.u.ActiveShare = clamp01(safeRatio(ua.u.ActiveSeconds, totalActiveSecs))
		ua.u.FavoriteModel = ua.modelFavName
		out = append(out, ua.u)
	}
	slices.SortFunc(out, func(a, b UserUsage) int {
		if a.TotalTokens != b.TotalTokens {
			if a.TotalTokens > b.TotalTokens {
				return -1
			}
			return 1
		}
		if a.ActiveSeconds != b.ActiveSeconds {
			if a.ActiveSeconds > b.ActiveSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(a.UserID, b.UserID)
	})
	return out
}

func finalizeModels(models map[string]*modelAccum) []ModelUsage {
	out := make([]ModelUsage, 0, len(models))
	for _, ma := range models {
		ma.m.CacheHitRate = clamp01(safeRatio(float64(ma.m.CacheReadTokens), float64(ma.m.InputTokens)))
		ma.m.ActiveSeconds = cleanFloat(ma.m.ActiveSeconds)
		ma.m.DecodeTPS = cleanFloat(safeRatio(float64(ma.streamOut), ma.streamSecs))
		ma.m.StreamSamples = len(ma.ttftMs)
		if len(ma.ttftMs) > 0 {
			slices.Sort(ma.ttftMs)
			ma.m.TTFTP50Ms = cleanFloat(percentile(ma.ttftMs, 0.50))
			ma.m.TTFTP95Ms = cleanFloat(percentile(ma.ttftMs, 0.95))
		}
		if len(ma.warmTTFTMs) > 0 {
			slices.Sort(ma.warmTTFTMs)
			ma.m.WarmTTFTP50Ms = cleanFloat(percentile(ma.warmTTFTMs, 0.50))
		}
		if len(ma.coldTTFTMs) > 0 {
			slices.Sort(ma.coldTTFTMs)
			ma.m.ColdTTFTP50Ms = cleanFloat(percentile(ma.coldTTFTMs, 0.50))
		}
		if len(ma.inputs) > 0 {
			slices.Sort(ma.inputs)
			ma.m.InputP50 = int64(math.Round(percentile(ma.inputs, 0.50)))
			ma.m.InputP95 = int64(math.Round(percentile(ma.inputs, 0.95)))
		}
		out = append(out, ma.m)
	}
	slices.SortFunc(out, func(a, b ModelUsage) int {
		if a.TotalTokens != b.TotalTokens {
			if a.TotalTokens > b.TotalTokens {
				return -1
			}
			return 1
		}
		if a.Requests != b.Requests {
			if a.Requests > b.Requests {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Model, b.Model)
	})
	return out
}

func finalizeKinds(kinds map[Kind]*KindUsage) []KindUsage {
	out := make([]KindUsage, 0, len(kinds))
	for _, ka := range kinds {
		ka.ActiveSeconds = cleanFloat(ka.ActiveSeconds)
		out = append(out, *ka)
	}
	slices.SortFunc(out, func(a, b KindUsage) int {
		if a.ActiveSeconds != b.ActiveSeconds {
			if a.ActiveSeconds > b.ActiveSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	return out
}

func finalizeDenials(denials map[string]int64, totalDenied int64) []DenialUsage {
	out := make([]DenialUsage, 0, len(denials))
	for reason, cnt := range denials {
		out = append(out, DenialUsage{
			Reason: reason,
			Count:  cnt,
			Share:  clamp01(safeRatio(float64(cnt), float64(totalDenied))),
		})
	}
	slices.SortFunc(out, func(a, b DenialUsage) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Reason, b.Reason)
	})
	return out
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if len(sorted) == 1 {
		return sorted[0]
	}
	pos := p * float64(len(sorted)-1)
	lo := int(math.Floor(pos))
	hi := int(math.Ceil(pos))
	if lo == hi {
		return sorted[lo]
	}
	frac := pos - float64(lo)
	return sorted[lo] + frac*(sorted[hi]-sorted[lo])
}

func safeRatio(num, den float64) float64 {
	if den <= 0 || math.IsNaN(num) || math.IsNaN(den) || math.IsInf(num, 0) || math.IsInf(den, 0) {
		return 0
	}
	return cleanFloat(num / den)
}

func cleanFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func clamp01(v float64) float64 {
	v = cleanFloat(v)
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// truncateLocal rounds t down to a bucket boundary in the time zone of the viewer, so that a day starts at midnight.
func truncateLocal(t time.Time, bucket time.Duration, tzOffsetMinutes int) time.Time {
	offset := time.Duration(tzOffsetMinutes) * time.Minute

	return t.Add(offset).Truncate(bucket).Add(-offset)
}
