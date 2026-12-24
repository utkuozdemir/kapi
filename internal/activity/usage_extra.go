package activity

import (
	"math"
	"slices"
	"strings"
	"time"
)

// ClientUsage holds aggregated usage and speed metrics for one Client.
type ClientUsage struct {
	ClientID        string
	Requests        int64
	Denied          int64
	Errors          int64
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	TotalTokens     int64
	CacheHitRate    float64
	ActiveSeconds   float64
	TTFTP50Ms       float64
	DecodeTPS       float64
	FavoriteModel   string
	LastUsedAt      time.Time
}

// EndpointUsage holds aggregated usage for one API endpoint route.
type EndpointUsage struct {
	Endpoint      string
	Requests      int64
	Errors        int64
	TotalTokens   int64
	ActiveSeconds float64
}

// UpstreamUsage holds aggregated usage and speed metrics for one Upstream.
type UpstreamUsage struct {
	Upstream      string
	Requests      int64
	Errors        int64
	TotalTokens   int64
	ActiveSeconds float64
	TTFTP50Ms     float64
	DecodeTPS     float64
}

// ErrorUsage holds counts and share for one non-denied failure reason and HTTP status.
type ErrorUsage struct {
	Reason string
	Status int
	Count  int64
	Share  float64
}

// UsageRecords holds notable personal milestones within the queried window.
type UsageRecords struct {
	LongestRequestID   uint64
	LongestDurationMs  int64
	LargestInputID     uint64
	LargestInputTokens int64
	PeakDecodeID       uint64
	PeakDecodeTPS      float64
	ActiveDays         int
	CurrentStreakDays  int
	BusiestWeekday     int
	BusiestHour        int
}

type clientAccum struct {
	c            ClientUsage
	modelCounts  map[string]int64
	modelFavName string
	modelFavCnt  int64
	streamOut    int64
	streamSecs   float64
	ttftMs       []float64
	lastNs       int64
}

type upstreamAccum struct {
	u          UpstreamUsage
	streamOut  int64
	streamSecs float64
	ttftMs     []float64
}

type errorKey struct {
	reason string
	status int
}

type recordsAccum struct {
	longestID     uint64
	longestDurNs  int64
	largestInID   uint64
	largestInTok  int64
	peakDecodeID  uint64
	peakDecodeTPS float64
}

func ensureClientAccum(clients map[string]*clientAccum, id string) *clientAccum {
	ca, ok := clients[id]
	if !ok {
		ca = &clientAccum{
			c:           ClientUsage{ClientID: id},
			modelCounts: map[string]int64{},
		}
		clients[id] = ca
	}

	return ca
}

func ensureUpstreamAccum(upstreams map[string]*upstreamAccum, id string) *upstreamAccum {
	ua, ok := upstreams[id]
	if !ok {
		ua = &upstreamAccum{
			u: UpstreamUsage{Upstream: id},
		}
		upstreams[id] = ua
	}

	return ua
}

// ClassifyHTTPStatusReason maps an error HTTP status code to a stable reason code.
func ClassifyHTTPStatusReason(status int) string {
	switch {
	case status == 499:
		return "client_canceled"
	case status == 429:
		return "upstream_capacity"
	case status >= 500:
		return "upstream_error"
	default:
		return "request_error"
	}
}

func (a *usageAccumulator) recordError(r usageRow) {
	reason := r.reason
	if reason == "" {
		reason = ClassifyHTTPStatusReason(r.status)
	}
	a.errors[errorKey{reason: reason, status: r.status}]++
}

func (a *usageAccumulator) recordExtraDimensions(
	r usageRow,
	isErr bool,
	inTok, cacheTok, outTok, totTok int64,
	durSec float64,
) {
	a.recordClient(r, isErr, inTok, cacheTok, outTok, totTok, durSec)
	a.recordEndpoint(r, isErr, totTok, durSec)
	a.recordUpstream(r, isErr, outTok, totTok, durSec)
	a.recordHeatmapAndRecords(r, inTok, outTok, durSec)
}

func (a *usageAccumulator) recordClient(
	r usageRow,
	isErr bool,
	inTok, cacheTok, outTok, totTok int64,
	durSec float64,
) {
	if r.clientID == "" {
		return
	}
	ca := ensureClientAccum(a.clients, r.clientID)
	ca.c.Requests++
	if isErr {
		ca.c.Errors++
	}
	ca.c.InputTokens += inTok
	ca.c.CacheReadTokens += cacheTok
	ca.c.OutputTokens += outTok
	ca.c.TotalTokens += totTok
	ca.c.ActiveSeconds += durSec
	if r.atNs > ca.lastNs {
		ca.lastNs = r.atNs
	}
	if r.model != "" {
		cnt := ca.modelCounts[r.model] + 1
		ca.modelCounts[r.model] = cnt
		if cnt > ca.modelFavCnt || (cnt == ca.modelFavCnt && r.model < ca.modelFavName) {
			ca.modelFavCnt = cnt
			ca.modelFavName = r.model
		}
	}
	if r.stream {
		if r.ttftNs > 0 {
			ca.ttftMs = append(ca.ttftMs, float64(r.ttftNs)/float64(time.Millisecond))
		}
		if r.decodeSeconds > 0 && !math.IsNaN(r.decodeSeconds) && !math.IsInf(r.decodeSeconds, 0) && outTok > 0 {
			ca.streamOut += outTok
			ca.streamSecs += r.decodeSeconds
		}
	}
}

func (a *usageAccumulator) recordEndpoint(r usageRow, isErr bool, totTok int64, durSec float64) {
	ep := r.endpoint
	if ep == "" {
		return
	}
	ea, ok := a.endpoints[ep]
	if !ok {
		ea = &EndpointUsage{Endpoint: ep}
		a.endpoints[ep] = ea
	}
	ea.Requests++
	if isErr {
		ea.Errors++
	}
	ea.TotalTokens += totTok
	ea.ActiveSeconds += durSec
}

func (a *usageAccumulator) recordUpstream(r usageRow, isErr bool, outTok, totTok int64, durSec float64) {
	ua := ensureUpstreamAccum(a.upstreams, r.upstream)
	ua.u.Requests++
	if isErr {
		ua.u.Errors++
	}
	ua.u.TotalTokens += totTok
	ua.u.ActiveSeconds += durSec
	if r.stream {
		if r.ttftNs > 0 {
			ua.ttftMs = append(ua.ttftMs, float64(r.ttftNs)/float64(time.Millisecond))
		}
		if r.decodeSeconds > 0 && !math.IsNaN(r.decodeSeconds) && !math.IsInf(r.decodeSeconds, 0) && outTok > 0 {
			ua.streamOut += outTok
			ua.streamSecs += r.decodeSeconds
		}
	}
}

func (a *usageAccumulator) recordHeatmapAndRecords(r usageRow, inTok, outTok int64, durSec float64) {
	shifted := time.Unix(0, r.atNs+a.tzOffsetNs).UTC()
	weekday := (int(shifted.Weekday()) + 6) % 7 // 0=Monday .. 6=Sunday
	hour := shifted.Hour()
	cell := weekday*24 + hour
	if cell >= 0 && cell < len(a.heatmapSecs) {
		a.heatmapSecs[cell] += durSec
	}

	dayNum := shifted.Unix() / 86400
	a.activeDaySet[dayNum] = struct{}{}

	if !r.denied && r.status < 400 {
		if r.durationNs > a.records.longestDurNs {
			a.records.longestDurNs = r.durationNs
			a.records.longestID = r.id
		}
		if inTok > a.records.largestInTok {
			a.records.largestInTok = inTok
			a.records.largestInID = r.id
		}
	}
	if r.stream && r.decodeSeconds >= 0.2 && !math.IsNaN(r.decodeSeconds) && !math.IsInf(r.decodeSeconds, 0) &&
		outTok >= 10 {
		tps := float64(outTok) / r.decodeSeconds
		if tps > a.records.peakDecodeTPS {
			a.records.peakDecodeTPS = tps
			a.records.peakDecodeID = r.id
		}
	}
}

func (a *usageAccumulator) finalizeBucketPerf(ts *UsageTimeseries) {
	for i := range a.numBuckets {
		ts.BucketActiveSeconds[i] = cleanFloat(ts.BucketActiveSeconds[i])
		if len(a.bucketTTFTMs[i]) > 0 {
			slices.Sort(a.bucketTTFTMs[i])
			ts.BucketTTFTP50Ms[i] = cleanFloat(percentile(a.bucketTTFTMs[i], 0.50))
		}
		if a.bucketStreamSec[i] > 0 && a.bucketStreamOut[i] > 0 {
			ts.BucketDecodeTPS[i] = cleanFloat(safeRatio(float64(a.bucketStreamOut[i]), a.bucketStreamSec[i]))
		}
	}
}

func finalizeClients(clients map[string]*clientAccum) []ClientUsage {
	out := make([]ClientUsage, 0, len(clients))
	for _, ca := range clients {
		ca.c.CacheHitRate = clamp01(safeRatio(float64(ca.c.CacheReadTokens), float64(ca.c.InputTokens)))
		ca.c.ActiveSeconds = cleanFloat(ca.c.ActiveSeconds)
		ca.c.DecodeTPS = cleanFloat(safeRatio(float64(ca.streamOut), ca.streamSecs))
		ca.c.FavoriteModel = ca.modelFavName
		if ca.lastNs > 0 {
			ca.c.LastUsedAt = time.Unix(0, ca.lastNs).UTC()
		}
		if len(ca.ttftMs) > 0 {
			slices.Sort(ca.ttftMs)
			ca.c.TTFTP50Ms = cleanFloat(percentile(ca.ttftMs, 0.50))
		}
		out = append(out, ca.c)
	}
	slices.SortFunc(out, func(a, b ClientUsage) int {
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
		return strings.Compare(a.ClientID, b.ClientID)
	})

	return out
}

func finalizeEndpoints(endpoints map[string]*EndpointUsage) []EndpointUsage {
	out := make([]EndpointUsage, 0, len(endpoints))
	for _, ea := range endpoints {
		ea.ActiveSeconds = cleanFloat(ea.ActiveSeconds)
		out = append(out, *ea)
	}
	slices.SortFunc(out, func(a, b EndpointUsage) int {
		if a.Requests != b.Requests {
			if a.Requests > b.Requests {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Endpoint, b.Endpoint)
	})

	return out
}

func finalizeUpstreams(upstreams map[string]*upstreamAccum) []UpstreamUsage {
	out := make([]UpstreamUsage, 0, len(upstreams))
	for _, ua := range upstreams {
		ua.u.ActiveSeconds = cleanFloat(ua.u.ActiveSeconds)
		ua.u.DecodeTPS = cleanFloat(safeRatio(float64(ua.streamOut), ua.streamSecs))
		if len(ua.ttftMs) > 0 {
			slices.Sort(ua.ttftMs)
			ua.u.TTFTP50Ms = cleanFloat(percentile(ua.ttftMs, 0.50))
		}
		out = append(out, ua.u)
	}
	slices.SortFunc(out, func(a, b UpstreamUsage) int {
		if a.ActiveSeconds != b.ActiveSeconds {
			if a.ActiveSeconds > b.ActiveSeconds {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Upstream, b.Upstream)
	})

	return out
}

func finalizeErrors(errs map[errorKey]int64, totalErrors int64) []ErrorUsage {
	out := make([]ErrorUsage, 0, len(errs))
	for k, cnt := range errs {
		out = append(out, ErrorUsage{
			Reason: k.reason,
			Status: k.status,
			Count:  cnt,
			Share:  clamp01(safeRatio(float64(cnt), float64(totalErrors))),
		})
	}
	slices.SortFunc(out, func(a, b ErrorUsage) int {
		if a.Count != b.Count {
			if a.Count > b.Count {
				return -1
			}
			return 1
		}
		if a.Reason != b.Reason {
			return strings.Compare(a.Reason, b.Reason)
		}
		if a.Status < b.Status {
			return -1
		}
		if a.Status > b.Status {
			return 1
		}
		return 0
	})

	return out
}

func finalizeHeatmap(secs []float64) []int64 {
	out := make([]int64, len(secs))
	for i, s := range secs {
		if s > 0 {
			out[i] = max(1, int64(math.Round(s)))
		}
	}

	return out
}

func (a *usageAccumulator) finalizeRecords() *UsageRecords {
	if len(a.activeDaySet) == 0 {
		return nil
	}

	busiestCell := -1
	busiestVal := 0.0
	for i, v := range a.heatmapSecs {
		if v > busiestVal {
			busiestVal = v
			busiestCell = i
		}
	}
	busiestWeekday := -1
	busiestHour := -1
	if busiestCell >= 0 {
		busiestWeekday = busiestCell / 24
		busiestHour = busiestCell % 24
	}

	endDay := time.Unix(0, a.untilNs+a.tzOffsetNs).UTC().Unix() / 86400
	streak := 0
	checkDay := endDay
	if _, ok := a.activeDaySet[checkDay]; !ok {
		checkDay--
	}
	for {
		if _, ok := a.activeDaySet[checkDay]; !ok {
			break
		}
		streak++
		checkDay--
	}

	return &UsageRecords{
		LongestRequestID:   a.records.longestID,
		LongestDurationMs:  a.records.longestDurNs / int64(time.Millisecond),
		LargestInputID:     a.records.largestInID,
		LargestInputTokens: a.records.largestInTok,
		PeakDecodeID:       a.records.peakDecodeID,
		PeakDecodeTPS:      cleanFloat(a.records.peakDecodeTPS),
		ActiveDays:         len(a.activeDaySet),
		CurrentStreakDays:  streak,
		BusiestWeekday:     busiestWeekday,
		BusiestHour:        busiestHour,
	}
}
