package proxy

import (
	"net/http"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
)

// SetUpstream makes "mac" the only upstream, and clients can leave out its ID in the names of its models.
func SetUpstream(cfg *config.Config, up config.UpstreamConfig) {
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": up}
	cfg.DefaultUpstreams = []string{"mac"}
}

// SetQueueKeepaliveTimings overrides the queue keepalive delays for tests.
func (s *Server) SetQueueKeepaliveTimings(initial, interval time.Duration) {
	s.queueKeepaliveInitial = initial
	s.queueKeepaliveInterval = interval
}

// StartQueueKeepaliveForTest starts a queue keepalive directly and returns
// a stop function reporting whether it committed.
func StartQueueKeepaliveForTest(w http.ResponseWriter, initial, interval time.Duration) func() bool {
	k := startQueueKeepalive(w, initial, interval, false)
	return k.stop
}

// InferenceEndpoints returns every inference endpoint, and whether it takes a multipart body.
func InferenceEndpoints() map[string]bool {
	endpoints := make(map[string]bool, len(inferenceRoutes))
	for e, spec := range inferenceRoutes {
		endpoints[string(e)] = spec.BodyFormat == bodyFormatMultipart
	}

	return endpoints
}
