package config

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// maxModelPatternLen is the longest model name which clients can send, see usage.MaxModelBytes.
const maxModelPatternLen = 256

var ownTypes = []string{"omlx", "ollama", "vllm", "llamacpp", "lmstudio", "sglang", "generic"}

// providerURLs contains the default address of each provider.
var providerURLs = map[string]string{
	"openrouter": "https://openrouter.ai/api/v1",
	"openai":     "https://api.openai.com/v1",
	"anthropic":  "https://api.anthropic.com/v1",
	"google":     "https://generativelanguage.googleapis.com/v1beta/openai",
}

// UpstreamTypes returns the values which upstreams.<id>.type can have.
func UpstreamTypes() []string {
	return append(slices.Clone(ownTypes), slices.Sorted(maps.Keys(providerURLs))...)
}

func isValidUpstreamType(t string) bool {
	return slices.Contains(UpstreamTypes(), t)
}

// IsProvider reports whether upstreams of this type are providers on the internet.
func IsProvider(t string) bool {
	return providerURLs[t] != ""
}

// APIBase returns the address below which an upstream has "/models" and "/chat/completions". A URL with a path is
// used as it is, and one without a path gets "/v1".
func APIBase(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil {
		return nil, errors.New("invalid URL") // the error of url.Parse contains the URL, which can have a password
	}
	u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
	if port := u.Port(); (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
	}
	if u.Path == "" {
		u.Path = "/v1"
	}

	return u, nil
}

// SameAddress reports whether requests to both upstreams go to the same place, so that they can have the same API key.
func (uc UpstreamConfig) SameAddress(other UpstreamConfig) bool {
	a, errA := APIBase(uc.URL)
	b, errB := APIBase(other.URL)

	return errA == nil && errB == nil && a.String() == b.String()
}

// OffersModel reports whether clients can use a model of the upstream. The name is the one on the upstream.
func (uc UpstreamConfig) OffersModel(name string) bool {
	return len(uc.Models) == 0 ||
		slices.ContainsFunc(uc.Models, func(pattern string) bool { return matchesModelPattern(pattern, name) })
}

// matchesModelPattern compares without upper and lower case. "*" matches any text, also with a slash.
func matchesModelPattern(pattern, name string) bool {
	parts := strings.Split(strings.ToLower(pattern), "*")
	name, ok := strings.CutPrefix(strings.ToLower(name), parts[0])
	if !ok || len(parts) == 1 {
		return ok && name == ""
	}
	last := parts[len(parts)-1]
	for _, part := range parts[1 : len(parts)-1] {
		_, after, found := strings.Cut(name, part)
		if !found {
			return false
		}
		name = after
	}

	return strings.HasSuffix(name, last)
}

func normalizeModelPatterns(raw []string) ([]string, error) {
	if slices.Contains(raw, "*") {
		return nil, nil
	}
	var out []string
	for _, pattern := range raw {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" || len(pattern) > maxModelPatternLen {
			return nil, fmt.Errorf("a pattern must have 1 to %d characters", maxModelPatternLen)
		}
		if !slices.Contains(out, pattern) {
			out = append(out, pattern)
		}
	}

	return out, nil
}

var nonIDChars = regexp.MustCompile(`[^a-z0-9]+`)

// IDFromName makes an ID from a display name, or returns an empty string when the name has no usable character.
func IDFromName(name string) string {
	return strings.Trim(nonIDChars.ReplaceAllString(strings.ToLower(name), "_"), "_")
}

// IsValidID reports whether the ID of an object has the allowed format.
func IsValidID(id string) bool {
	return idPattern.MatchString(id)
}
