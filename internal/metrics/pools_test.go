package metrics_test

import (
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/metrics"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestMetricsSinglePoolEmitsPoolGauges(t *testing.T) {
	cfg := config.Config{
		Upstreams: map[string]config.UpstreamConfig{"mac": {URL: "http://127.0.0.1:8000"}},
		Users:     map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}},
		Clients:   map[string]config.ClientConfig{"a": {User: "alice", Key: "k"}},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	reg := prometheus.NewRegistry()
	metrics.New(eng, reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	found := make(map[string]bool)
	for _, mf := range mfs {
		found[mf.GetName()] = true
	}
	for _, want := range []string{
		"kapi_pool_access_level",
		"kapi_pool_access_level_end_timestamp_seconds",
		"kapi_pool_max_concurrent_requests",
		"kapi_pool_active_requests",
		"kapi_pool_user_access_state",
		"kapi_pool_user_available_at_timestamp_seconds",
	} {
		if !found[want] {
			t.Fatalf("expected pool metric %s in single-pool mode", want)
		}
	}
}

func TestMetricsOfSeveralPools(t *testing.T) {
	cfg := config.Config{
		Pools: map[string]config.PoolConfig{
			"host_a": {Name: "Host A", MaxConcurrentRequests: 2},
			"host_b": {Name: "Host B", MaxConcurrentRequests: 4},
		},
		Upstreams: map[string]config.UpstreamConfig{
			"up_a": {Name: "A", URL: "http://127.0.0.1:8001", Pool: "host_a"},
			"up_b": {Name: "B", URL: "http://127.0.0.1:8002", Pool: "host_b"},
		},
		Users:   map[string]config.UserConfig{"alice": {Name: "Alice", Role: config.RoleAdmin}},
		Clients: map[string]config.ClientConfig{"a": {User: "alice", Key: "k"}},
	}
	eng, err := policy.New(cfg, "", time.Now)
	if err != nil {
		t.Fatalf("policy.New: %v", err)
	}
	eng.UpdateDiscoveredModels([]string{"up_a/shared-llm", "up_b/shared-llm"})
	eng.RecordUpstreamRuntime("up_a", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{"shared-llm": {State: policy.ModelStateLoaded}},
	})
	eng.RecordUpstreamRuntime("up_b", policy.UpstreamRuntime{
		Models: map[string]policy.ModelRuntime{"shared-llm": {State: policy.ModelStateUnloaded}},
	})

	reg := prometheus.NewRegistry()
	metrics.New(eng, reg)

	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}

	found := make(map[string]int)
	for _, mf := range mfs {
		found[mf.GetName()] = len(mf.GetMetric())
	}

	for _, name := range []string{
		"kapi_pool_access_level",
		"kapi_pool_access_level_end_timestamp_seconds",
		"kapi_pool_max_concurrent_requests",
		"kapi_pool_active_requests",
		"kapi_pool_user_access_state",
		"kapi_pool_user_available_at_timestamp_seconds",
	} {
		if found[name] != 2 {
			t.Fatalf("expected 2 series for %s, got %d", name, found[name])
		}
	}
	if found["kapi_model_loaded"] != 2 {
		t.Fatalf(
			"expected 2 kapi_model_loaded series for the same model on two upstreams, got %d",
			found["kapi_model_loaded"],
		)
	}
}
