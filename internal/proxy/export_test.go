package proxy

import "github.com/utkuozdemir/kapi/internal/config"

// SetUpstream makes "mac" the only upstream, and clients can leave out its ID in the names of its models.
func SetUpstream(cfg *config.Config, up config.UpstreamConfig) {
	cfg.Upstreams = map[string]config.UpstreamConfig{"mac": up}
	cfg.DefaultUpstreams = []string{"mac"}
}
