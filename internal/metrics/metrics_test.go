package metrics_test

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestCollectorEmitsFreshMetricsWithoutStaleLabels(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Upstream.MaxConcurrentRequests = 8
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin},
		"bob":   {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "k1"},
		"bob_cli":   {User: "bob", Key: "k2"},
	}

	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	eng, err := policy.New(cfg, "", func() time.Time { return now })
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)

	dec, lease := eng.Admit("alice", "alice_cli", "m1", func() {})
	require.True(t, dec.Allowed)
	lease.Release()
	col.Record(activity.Record{
		UserID:          "alice",
		UserName:        "Alice",
		ClientID:        "alice_cli",
		Model:           "m1",
		Endpoint:        "/v1/chat/completions",
		Stream:          true,
		Status:          200,
		Duration:        1500 * time.Millisecond,
		TTFT:            100 * time.Millisecond,
		DecodeSeconds:   0.5,
		HasUsage:        true,
		InputTokens:     100,
		CacheReadTokens: 80,
		OutputTokens:    20,
	})

	mfs, err := reg.Gather()
	require.NoError(t, err)

	names := make(map[string]int)
	for _, mf := range mfs {
		names[mf.GetName()] = len(mf.GetMetric())
	}

	require.Equal(t, 1, names["kapi_group_access_level"])
	require.Equal(t, 1, names["kapi_max_concurrent_requests"])
	require.Equal(t, 2, names["kapi_user_info"])
	require.Equal(t, 2, names["kapi_user_access_state"])
	require.Equal(t, 1, names["kapi_input_tokens_total"])
	require.Equal(t, 1, names["kapi_stream_output_tokens_total"])
	require.Equal(t, 1, names["kapi_decode_seconds_total"])

	assertUserInfoAndIDLabels(t, mfs)

	col.RecordStorageError("write")
	mfs, err = reg.Gather()
	require.NoError(t, err)
	var foundStorageErr bool
	for _, mf := range mfs {
		if mf.GetName() == "kapi_storage_errors_total" {
			require.Len(t, mf.GetMetric(), 1)
			require.InDelta(t, 1.0, mf.GetMetric()[0].GetCounter().GetValue(), 0.001)
			foundStorageErr = true
		}
	}
	require.True(t, foundStorageErr)

	for _, mf := range mfs {
		if mf.GetName() == "kapi_max_concurrent_requests" {
			require.InDelta(t, 8.0, mf.GetMetric()[0].GetGauge().GetValue(), 0.001)
		}
	}

	// Runtime telemetry gauges appear on success and vanish on poll error.
	eng.RecordNamedUpstreamHealth("default", "omlx-main", "omlx", "http://127.0.0.1:8000", true, 1, "")
	eng.UpdateDiscoveredModelsWithMeta([]policy.DiscoveredModel{{ID: "m1", Upstream: "default"}})
	used := int64(40 << 30)
	limit := int64(100 << 30)
	eng.RecordUpstreamRuntime("default", policy.UpstreamRuntime{
		MemoryUsedBytes:  &used,
		MemoryLimitBytes: &limit,
		Models:           map[string]policy.ModelRuntime{"m1": {State: policy.ModelStateLoaded}},
	})

	mfs, err = reg.Gather()
	require.NoError(t, err)
	gaugeVals := make(map[string]float64)
	for _, mf := range mfs {
		if len(mf.GetMetric()) > 0 && mf.GetMetric()[0].GetGauge() != nil {
			gaugeVals[mf.GetName()] = mf.GetMetric()[0].GetGauge().GetValue()
		}
	}
	require.InDelta(t, float64(used), gaugeVals["kapi_upstream_memory_used_bytes"], 0.001)
	require.InDelta(t, float64(limit), gaugeVals["kapi_upstream_memory_limit_bytes"], 0.001)
	require.InDelta(t, 1.0, gaugeVals["kapi_model_loaded"], 0.001)

	eng.RecordUpstreamRuntimeError("default", "status 503")
	mfs, err = reg.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		require.NotEqual(t, "kapi_upstream_memory_used_bytes", mf.GetName())
		require.NotEqual(t, "kapi_upstream_memory_limit_bytes", mf.GetName())
		require.NotEqual(t, "kapi_model_loaded", mf.GetName())
	}
}

func TestQueueWaitHistogramOnlyObservesWaitedRequests(t *testing.T) {
	cfg := config.Default()
	cfg.Upstream.URL = "http://127.0.0.1:8000"
	cfg.Users = map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}}
	cfg.Clients = map[string]config.ClientConfig{"alice_cli": {User: "alice", Key: "k1"}}

	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"m1"})

	reg := prometheus.NewRegistry()
	col := metrics.New(eng, reg)

	col.Record(activity.Record{
		UserID: "alice", ClientID: "alice_cli", Model: "m1", Endpoint: "/v1/chat/completions",
		Status: 200, Duration: time.Second, Group: "default", QueueWait: 0, QueueWaitReason: "slot",
	})
	col.Record(activity.Record{
		UserID: "alice", ClientID: "alice_cli", Model: "m1", Endpoint: "/v1/chat/completions",
		Status: 200, Duration: 2 * time.Second, Group: "default", QueueWait: 7 * time.Second, QueueWaitReason: "slot",
	})

	mfs, err := reg.Gather()
	require.NoError(t, err)
	for _, mf := range mfs {
		if mf.GetName() != "kapi_group_queue_wait_seconds" {
			continue
		}
		require.Len(t, mf.GetMetric(), 1)
		require.Equal(t, "default", metricLabel(mf.GetMetric()[0], "group"))
		require.Equal(t, "slot", metricLabel(mf.GetMetric()[0], "reason"))
		require.Equal(t, uint64(1), mf.GetMetric()[0].GetHistogram().GetSampleCount())
		require.InDelta(t, 7.0, mf.GetMetric()[0].GetHistogram().GetSampleSum(), 0.001)

		return
	}
	t.Fatal("kapi_group_queue_wait_seconds not emitted")
}

func metricLabel(m *dto.Metric, key string) string {
	for _, lp := range m.GetLabel() {
		if lp.GetName() == key {
			return lp.GetValue()
		}
	}

	return ""
}

func assertUserInfoAndIDLabels(t *testing.T, mfs []*dto.MetricFamily) {
	t.Helper()

	for _, mf := range mfs {
		switch mf.GetName() {
		case "kapi_user_info":
			seen := make(map[string]string)
			for _, m := range mf.GetMetric() {
				require.InDelta(t, 1.0, m.GetGauge().GetValue(), 0.001)
				seen[metricLabel(m, "user")] = metricLabel(m, "name")
			}
			require.Equal(t, map[string]string{"alice": "Alice", "bob": "Bob"}, seen)
		case "kapi_user_access_state", "kapi_input_tokens_total":
			for _, m := range mf.GetMetric() {
				require.Contains(t, []string{"alice", "bob"}, metricLabel(m, "user"))
			}
		}
	}
}
