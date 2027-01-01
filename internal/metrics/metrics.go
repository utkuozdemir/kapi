package metrics

import (
	"strconv"
	"sync"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

// Collector owns all kapi Prometheus metrics, emitting policy and active-request
// snapshots fresh on every scrape to eliminate stale label churn.
type Collector struct {
	engine *policy.Engine

	mu        sync.Mutex
	initedTok map[policy.ActiveKey]struct{}

	requestsTotal       *prometheus.CounterVec
	inputTokensTotal    *prometheus.CounterVec
	cacheReadTokens     *prometheus.CounterVec
	outputTokensTotal   *prometheus.CounterVec
	streamOutputTokens  *prometheus.CounterVec
	decodeSecondsTotal  *prometheus.CounterVec
	ttftSeconds         *prometheus.HistogramVec
	requestDurationSecs *prometheus.HistogramVec
	deniedRequestsTotal *prometheus.CounterVec
	authRejectedTotal   *prometheus.CounterVec
	storageErrorsTotal  *prometheus.CounterVec

	userInfoDesc            *prometheus.Desc
	poolUserAvailableAtDesc *prometheus.Desc
	modelMemberEnabledDesc  *prometheus.Desc
	activeRequestsDesc      *prometheus.Desc
	activeSecondsTotalDesc  *prometheus.Desc
	userBudgetUsedDesc      *prometheus.Desc
	userBudgetLimitDesc     *prometheus.Desc
	userBudgetAvailDesc     *prometheus.Desc
	upstreamMemoryUsedDesc  *prometheus.Desc
	upstreamMemoryLimitDesc *prometheus.Desc
	modelLoadedDesc         *prometheus.Desc
	poolAccessLevelDesc     *prometheus.Desc
	poolAccessLevelEndDesc  *prometheus.Desc
	poolMaxConcurrentDesc   *prometheus.Desc
	poolActiveRequestsDesc  *prometheus.Desc
	poolQueuedRequestsDesc  *prometheus.Desc
	poolUserAccessStateDesc *prometheus.Desc
}

// New constructs a Collector and registers it with reg.
func New(engine *policy.Engine, reg prometheus.Registerer) *Collector {
	c := &Collector{
		engine:    engine,
		initedTok: make(map[policy.ActiveKey]struct{}),
		requestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_requests_total",
			Help: "Total inference requests handled by kapi.",
		}, []string{"user", "client", "model", "endpoint", "status"}),
		inputTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_input_tokens_total",
			Help: "Total prompt input tokens (cached plus uncached) across all protocols.",
		}, []string{"user", "client", "model"}),
		cacheReadTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_cache_read_input_tokens_total",
			Help: "Total prompt-cache read input tokens.",
		}, []string{"user", "client", "model"}),
		outputTokensTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_output_tokens_total",
			Help: "Total output tokens across all requests.",
		}, []string{"user", "client", "model"}),
		streamOutputTokens: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_stream_output_tokens_total",
			Help: "Total output tokens from streaming requests with a measurable decode interval.",
		}, []string{"user", "client", "model"}),
		decodeSecondsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_decode_seconds_total",
			Help: "Total streaming decode seconds from first to last content delta.",
		}, []string{"user", "client", "model"}),
		ttftSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kapi_ttft_seconds",
			Help:    "Time to first generated token delta for streaming requests, in seconds.",
			Buckets: []float64{0.02, 0.05, 0.1, 0.25, 0.5, 1, 2, 5, 15, 60},
		}, []string{"user", "client", "model"}),
		requestDurationSecs: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kapi_request_duration_seconds",
			Help:    "End-to-end upstream inference request duration, in seconds.",
			Buckets: []float64{0.1, 0.5, 1, 2, 5, 15, 30, 60, 180, 600},
		}, []string{"user", "client", "model"}),
		deniedRequestsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_denied_requests_total",
			Help: "Total inference requests denied by kapi policy.",
		}, []string{"user", "client", "model", "reason"}),
		authRejectedTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_auth_rejected_total",
			Help: "Total proxy requests rejected during authentication.",
		}, []string{"listener", "reason"}),
		storageErrorsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kapi_storage_errors_total",
			Help: "Total embedded request-event storage errors.",
		}, []string{"op"}),
		userInfoDesc: prometheus.NewDesc(
			"kapi_user_info",
			"Static metadata for configured and runtime users (value is always 1).",
			[]string{"user", "name"},
			nil,
		),
		modelMemberEnabledDesc: prometheus.NewDesc(
			"kapi_model_member_enabled",
			"Whether a model is enabled for member users (1=enabled, 0=disabled).",
			[]string{"model"}, nil,
		),
		activeRequestsDesc: prometheus.NewDesc(
			"kapi_active_requests",
			"Number of inference requests currently in flight.",
			[]string{"user", "client", "model"}, nil,
		),
		activeSecondsTotalDesc: prometheus.NewDesc(
			"kapi_request_active_seconds_total",
			"Cumulative active inference seconds (completed plus elapsed in-flight).",
			[]string{"user", "client", "model"}, nil,
		),
		userBudgetUsedDesc: prometheus.NewDesc(
			"kapi_user_budget_used_seconds",
			"Rolling active request seconds counted against a user budget.",
			[]string{"user", "budget"}, nil,
		),
		userBudgetLimitDesc: prometheus.NewDesc(
			"kapi_user_budget_limit_seconds",
			"Configured active request seconds limit for a user budget.",
			[]string{"user", "budget"}, nil,
		),
		userBudgetAvailDesc: prometheus.NewDesc(
			"kapi_user_budget_available_timestamp_seconds",
			"Unix timestamp when a user budget stops blocking requests (0=not blocking).",
			[]string{"user", "budget"}, nil,
		),
		upstreamMemoryUsedDesc: prometheus.NewDesc(
			"kapi_upstream_memory_used_bytes",
			"Current model memory usage reported by the upstream backend, in bytes.",
			[]string{"upstream"}, nil,
		),
		upstreamMemoryLimitDesc: prometheus.NewDesc(
			"kapi_upstream_memory_limit_bytes",
			"Model memory limit reported by the upstream backend, in bytes.",
			[]string{"upstream"}, nil,
		),
		modelLoadedDesc: prometheus.NewDesc(
			"kapi_model_loaded",
			"Whether a model is currently loaded (1=loaded, 0=loading or unloaded).",
			[]string{"upstream", "model"}, nil,
		),
		poolAccessLevelDesc: prometheus.NewDesc(
			"kapi_pool_access_level",
			"The highest access level which a user has in a pool: 0=normal, 1=high, 2=top, 3=exclusive.",
			[]string{"pool"},
			nil,
		),
		poolAccessLevelEndDesc: prometheus.NewDesc(
			"kapi_pool_access_level_end_timestamp_seconds",
			"Unix timestamp when the highest access level in a pool ends at the latest (0=normal, or no end).",
			[]string{"pool"},
			nil,
		),
		poolMaxConcurrentDesc: prometheus.NewDesc(
			"kapi_pool_max_concurrent_requests",
			"Configured concurrency limit for a pool (0=unlimited).",
			[]string{"pool"}, nil,
		),
		poolActiveRequestsDesc: prometheus.NewDesc(
			"kapi_pool_active_requests",
			"Counted in-flight inference requests in a pool.",
			[]string{"pool"}, nil,
		),
		poolQueuedRequestsDesc: prometheus.NewDesc(
			"kapi_pool_queued_requests",
			"Number of inference requests currently waiting in the queue of a pool.",
			[]string{"pool"}, nil,
		),
		poolUserAvailableAtDesc: prometheus.NewDesc(
			"kapi_pool_user_available_at_timestamp_seconds",
			"Earliest Unix timestamp when a user can run inference in a pool (0=now, -1=indefinite).",
			[]string{"pool", "user"}, nil,
		),
		poolUserAccessStateDesc: prometheus.NewDesc(
			"kapi_pool_user_access_state",
			"Per-pool per-user access state: 0=normal, 5=denied_blocked, 6=denied_blocked_indef, 7=low, 8=high, 9=top, 10=exclusive, 11=denied_exclusive.",
			[]string{"pool", "user"},
			nil,
		),
	}

	if reg != nil {
		reg.MustRegister(
			c,
			c.requestsTotal,
			c.inputTokensTotal,
			c.cacheReadTokens,
			c.outputTokensTotal,
			c.streamOutputTokens,
			c.decodeSecondsTotal,
			c.ttftSeconds,
			c.requestDurationSecs,
			c.deniedRequestsTotal,
			c.authRejectedTotal,
			c.storageErrorsTotal,
		)
	}

	return c
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.userInfoDesc
	ch <- c.poolUserAvailableAtDesc
	ch <- c.modelMemberEnabledDesc
	ch <- c.activeRequestsDesc
	ch <- c.activeSecondsTotalDesc
	ch <- c.userBudgetUsedDesc
	ch <- c.userBudgetLimitDesc
	ch <- c.userBudgetAvailDesc
	ch <- c.upstreamMemoryUsedDesc
	ch <- c.upstreamMemoryLimitDesc
	ch <- c.modelLoadedDesc
	ch <- c.poolAccessLevelDesc
	ch <- c.poolAccessLevelEndDesc
	ch <- c.poolMaxConcurrentDesc
	ch <- c.poolActiveRequestsDesc
	ch <- c.poolQueuedRequestsDesc
	ch <- c.poolUserAccessStateDesc
}

// Collect emits fresh policy and active-request metrics on every Prometheus scrape.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	snap := c.engine.MetricsSnapshot()

	for _, u := range snap.Users {
		ch <- prometheus.MustNewConstMetric(
			c.userInfoDesc, prometheus.GaugeValue, 1, u.ID, u.Name,
		)
		for _, bs := range u.Budgets {
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetUsedDesc, prometheus.GaugeValue, bs.UsedSeconds, u.ID, bs.ID,
			)
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetLimitDesc, prometheus.GaugeValue, bs.LimitSeconds, u.ID, bs.ID,
			)
			ch <- prometheus.MustNewConstMetric(
				c.userBudgetAvailDesc, prometheus.GaugeValue, float64(bs.AvailableAt), u.ID, bs.ID,
			)
		}
	}

	c.collectPools(ch, snap)

	for _, m := range snap.DiscoveredModels {
		v := 0.0
		if snap.ModelMemberEnabled[m] {
			v = 1.0
		}

		ch <- prometheus.MustNewConstMetric(
			c.modelMemberEnabledDesc, prometheus.GaugeValue, v, m,
		)
	}

	c.collectModelLoaded(ch, snap)

	for _, u := range snap.Upstreams {
		rt, ok := snap.UpstreamRuntime[u.ID]
		if !ok || rt.Error != "" {
			continue
		}
		if rt.MemoryUsedBytes != nil {
			ch <- prometheus.MustNewConstMetric(
				c.upstreamMemoryUsedDesc, prometheus.GaugeValue, float64(*rt.MemoryUsedBytes), u.ID,
			)
		}
		if rt.MemoryLimitBytes != nil && *rt.MemoryLimitBytes > 0 {
			ch <- prometheus.MustNewConstMetric(
				c.upstreamMemoryLimitDesc, prometheus.GaugeValue, float64(*rt.MemoryLimitBytes), u.ID,
			)
		}
	}

	for k, count := range snap.ActiveRequests {
		ch <- prometheus.MustNewConstMetric(
			c.activeRequestsDesc, prometheus.GaugeValue, float64(count), k.User, k.Client, k.Model,
		)
	}

	for k, secs := range snap.ActiveSecondsTotal {
		ch <- prometheus.MustNewConstMetric(
			c.activeSecondsTotalDesc, prometheus.CounterValue, secs, k.User, k.Client, k.Model,
		)
	}
}

// accessLevelGauges returns the highest level above normal in a pool, and when the last one of that level ends.
// The levels are sorted, the highest one comes first.
func accessLevelGauges(levels []policy.AccessLevelStatus) (level, end float64) {
	if len(levels) == 0 {
		return 0, 0
	}
	switch levels[0].Level {
	case policy.AccessLevelHigh:
		level = 1
	case policy.AccessLevelTop:
		level = 2
	case policy.AccessLevelExclusive:
		level = 3
	case policy.AccessLevelNormal, policy.AccessLevelLow:
		return 0, 0
	}
	for _, al := range levels {
		if al.Level != levels[0].Level {
			continue
		}
		if al.Until.IsZero() {
			return level, 0
		}
		end = max(end, float64(al.Until.Unix()))
	}

	return level, end
}

func (c *Collector) collectPools(ch chan<- prometheus.Metric, snap policy.Snapshot) {
	for _, g := range snap.Pools {
		level, end := accessLevelGauges(g.AccessLevels)
		ch <- prometheus.MustNewConstMetric(c.poolAccessLevelDesc, prometheus.GaugeValue, level, g.ID)
		ch <- prometheus.MustNewConstMetric(c.poolAccessLevelEndDesc, prometheus.GaugeValue, end, g.ID)
		ch <- prometheus.MustNewConstMetric(
			c.poolMaxConcurrentDesc, prometheus.GaugeValue, float64(g.MaxConcurrentRequests), g.ID,
		)
		ch <- prometheus.MustNewConstMetric(
			c.poolActiveRequestsDesc, prometheus.GaugeValue, float64(g.CountedActiveInFlight), g.ID,
		)
		ch <- prometheus.MustNewConstMetric(
			c.poolQueuedRequestsDesc, prometheus.GaugeValue, float64(g.QueuedRequests), g.ID,
		)
		for _, u := range snap.Users {
			access := snap.PoolUserAccess[g.ID][u.ID]
			ch <- prometheus.MustNewConstMetric(
				c.poolUserAccessStateDesc, prometheus.GaugeValue, float64(access.State), g.ID, u.ID,
			)
			ch <- prometheus.MustNewConstMetric(
				c.poolUserAvailableAtDesc, prometheus.GaugeValue, float64(access.AvailableAt), g.ID, u.ID,
			)
		}
	}
}

func (c *Collector) collectModelLoaded(ch chan<- prometheus.Metric, snap policy.Snapshot) {
	for _, m := range snap.DiscoveredModels {
		rt, ok := snap.ModelRuntime[m]
		if !ok {
			continue
		}
		loaded := 0.0
		if rt.State == policy.ModelStateLoaded {
			loaded = 1.0
		}
		upstreamID, _ := config.SplitModelID(m)
		ch <- prometheus.MustNewConstMetric(c.modelLoadedDesc, prometheus.GaugeValue, loaded, upstreamID, m)
	}
}

func (c *Collector) ensureTokenSeries(user, client, model string) {
	key := policy.ActiveKey{User: user, Client: client, Model: model}

	c.mu.Lock()
	_, ok := c.initedTok[key]
	if !ok {
		c.initedTok[key] = struct{}{}
	}
	c.mu.Unlock()

	if !ok {
		c.inputTokensTotal.WithLabelValues(user, client, model).Add(0)
		c.cacheReadTokens.WithLabelValues(user, client, model).Add(0)
		c.outputTokensTotal.WithLabelValues(user, client, model).Add(0)
	}
}

// RecordAuthRejected increments kapi_auth_rejected_total for a rejected proxy credential.
func (c *Collector) RecordAuthRejected(listener, reason string) {
	c.authRejectedTotal.WithLabelValues(listener, reason).Inc()
}

// RecordStorageError increments kapi_storage_errors_total for a failed activity storage operation.
func (c *Collector) RecordStorageError(op string) {
	c.storageErrorsTotal.WithLabelValues(op).Inc()
}

// Record records one completed or denied inference request from a single normalized Record.
func (c *Collector) Record(rec activity.Record) {
	if rec.Denied {
		c.deniedRequestsTotal.WithLabelValues(rec.UserID, rec.ClientID, rec.Model, rec.Reason).Inc()

		return
	}

	c.requestsTotal.WithLabelValues(rec.UserID, rec.ClientID, rec.Model, rec.Endpoint, strconv.Itoa(rec.Status)).Inc()
	c.requestDurationSecs.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Observe(rec.Duration.Seconds())

	if rec.HasUsage {
		c.ensureTokenSeries(rec.UserID, rec.ClientID, rec.Model)

		if rec.InputTokens > 0 {
			c.inputTokensTotal.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Add(float64(rec.InputTokens))
		}

		if rec.CacheReadTokens > 0 {
			c.cacheReadTokens.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Add(float64(rec.CacheReadTokens))
		}

		if rec.OutputTokens > 0 {
			c.outputTokensTotal.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Add(float64(rec.OutputTokens))
		}
	}

	if rec.Stream {
		if ttftSec := rec.TTFT.Seconds(); ttftSec > 0 {
			c.ttftSeconds.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Observe(ttftSec)
		}

		if rec.DecodeSeconds > 0 && rec.OutputTokens > 0 {
			c.decodeSecondsTotal.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Add(rec.DecodeSeconds)
			c.streamOutputTokens.WithLabelValues(rec.UserID, rec.ClientID, rec.Model).Add(float64(rec.OutputTokens))
		}
	}
}
