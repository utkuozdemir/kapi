package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/pflag"
)

const (
	defaultMaxBodyBytes       = 32 << 20 // 32 MiB
	defaultHeaderTimeout      = 5 * time.Minute
	defaultStreamWriteTimeout = 15 * time.Minute
	defaultQueueTimeout       = 4 * time.Minute
	defaultTurnDuration       = 30 * time.Second
	defaultActivityBufferSize = 1000
	maxActivityBufferSize     = 10000
	defaultStorageRetention   = 30 * 24 * time.Hour
)

// Role defines a User's permission level.
type Role string

const (
	RoleAdmin  Role = "admin"
	RoleMember Role = "member"
)

// MemberAccess defines whether a Model is allowed or denied for member Users by default.
type MemberAccess string

const (
	MemberAccessAllow MemberAccess = "allow"
	MemberAccessDeny  MemberAccess = "deny"
)

var idPattern = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*$`)

// Trusted auto-provisioning modes for --trusted-proxy-listen.
const (
	TrustedAutoProvisionDisabled = "disabled"
	TrustedAutoProvisionAllow    = "allow"
	TrustedAutoProvisionPaused   = "paused"
)

// Config holds the full declarative configuration for kapi.
type Config struct {
	ProxyListen          string                    `koanf:"proxy_listen"`
	TrustedProxyListen   string                    `koanf:"trusted_proxy_listen"`
	TrustedHeader        string                    `koanf:"trusted_header"`
	TrustedNameHeader    string                    `koanf:"trusted_name_header"`
	TrustedAutoProvision string                    `koanf:"trusted_auto_provision"`
	AdminListen          string                    `koanf:"admin_listen"`
	AdminHosts           []string                  `koanf:"admin_hosts"`
	StateFile            string                    `koanf:"state_file"`
	Storage              StorageConfig             `koanf:"storage"`
	MCP                  MCPConfig                 `koanf:"mcp"`
	MaxBodyBytes         int64                     `koanf:"max_body_bytes"`
	StripModelPrefixes   []string                  `koanf:"strip_model_prefixes"`
	DefaultUpstreams     []string                  `koanf:"default_upstreams"`
	Upstreams            map[string]UpstreamConfig `koanf:"upstreams"`
	Pools                map[string]PoolConfig     `koanf:"pools"`
	Policy               PolicyConfig              `koanf:"policy"`
	UI                   UIConfig                  `koanf:"ui"`
	Users                map[string]UserConfig     `koanf:"users"`
	Clients              map[string]ClientConfig   `koanf:"clients"`
	Models               map[string]ModelConfig    `koanf:"models"`
}

// ModelScores holds optional 0-100 capability and benchmark scores for display.
type ModelScores struct {
	Overall *int   `json:"overall,omitempty" koanf:"overall" yaml:"overall,omitempty"`
	Coding  *int   `json:"coding,omitempty"  koanf:"coding"  yaml:"coding,omitempty"`
	General *int   `json:"general,omitempty" koanf:"general" yaml:"general,omitempty"`
	Source  string `json:"source,omitempty"  koanf:"source"  yaml:"source,omitempty"`
	URL     string `json:"url,omitempty"     koanf:"url"     yaml:"url,omitempty"`
}

// HasAny reports whether at least one numeric score is configured.
func (s ModelScores) HasAny() bool {
	return s.Overall != nil || s.Coding != nil || s.General != nil
}

// ModelKind identifies the workload kind of a Model.
type ModelKind string

const (
	ModelKindChat      ModelKind = "chat"
	ModelKindEmbedding ModelKind = "embedding"
	ModelKindImage     ModelKind = "image"
	ModelKindAudio     ModelKind = "audio"
	ModelKindRerank    ModelKind = "rerank"
	ModelKindDecision  ModelKind = "decision"
)

// NormalizeModelKind maps upstream model_type / type values to a canonical kapi model kind.
// It returns "" when raw is empty or unrecognized.
func NormalizeModelKind(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "chat", "llm", "vlm", "text", "completion", "completions":
		return string(ModelKindChat)
	case "embedding", "embeddings":
		return string(ModelKindEmbedding)
	case "rerank", "reranker":
		return string(ModelKindRerank)
	case "audio", "audio_stt", "audio_tts", "stt", "tts", "asr", "speech", "transcription":
		return string(ModelKindAudio)
	case "decision", "systemone":
		return string(ModelKindDecision)
	case "image", "image_generation", "image_edit", "diffusion":
		return string(ModelKindImage)
	default:
		return ""
	}
}

// ModelCapabilities holds optional model capability flags used by client config generators.
type ModelCapabilities struct {
	Tools     *bool `json:"tools,omitempty"     koanf:"tools"     yaml:"tools,omitempty"`
	Reasoning *bool `json:"reasoning,omitempty" koanf:"reasoning" yaml:"reasoning,omitempty"`
	Vision    *bool `json:"vision,omitempty"    koanf:"vision"    yaml:"vision,omitempty"`
}

// HasAny reports whether at least one capability flag is configured.
func (c ModelCapabilities) HasAny() bool {
	return c.Tools != nil || c.Reasoning != nil || c.Vision != nil
}

// MergeDefaults returns a copy of c with any nil capability flags filled from fallback.
// Explicit false values in c are preserved because they are non-nil pointers.
func (c ModelCapabilities) MergeDefaults(fallback ModelCapabilities) ModelCapabilities {
	out := c
	if out.Tools == nil && fallback.Tools != nil {
		out.Tools = fallback.Tools
	}
	if out.Reasoning == nil && fallback.Reasoning != nil {
		out.Reasoning = fallback.Reasoning
	}
	if out.Vision == nil && fallback.Vision != nil {
		out.Vision = fallback.Vision
	}

	return out
}

// ModelID returns the full name of a model, "<upstream>/<model>".
func ModelID(upstreamID, name string) string {
	return upstreamID + "/" + name
}

// SplitModelID splits the full name of a model. An upstream ID never contains a slash, but a model name can.
func SplitModelID(id string) (upstreamID, name string) {
	upstreamID, name, ok := strings.Cut(id, "/")
	if !ok {
		return "", id
	}

	return upstreamID, name
}

// ResolvedPools returns all pools sorted by ID, with the default values and their upstreams.
func (c Config) ResolvedPools() []NamedPool {
	members := make(map[string][]NamedUpstream)
	for _, nu := range c.ResolvedUpstreams() {
		members[nu.Config.Pool] = append(members[nu.Config.Pool], nu)
	}

	out := make([]NamedPool, 0, len(members))
	for _, id := range slices.Sorted(maps.Keys(members)) {
		pc := c.Pools[id]
		pool := NamedPool{
			ID:                    id,
			Name:                  pc.Name,
			MaxConcurrentRequests: pc.MaxConcurrentRequests,
			QueueTimeout:          defaultQueueTimeout,
			TurnDuration:          defaultTurnDuration,
			Memory:                pc.Memory,
		}
		if pool.Name == "" {
			pool.Name = id
			for _, nu := range members[id] {
				if nu.ID == id {
					pool.Name = nu.Config.Name
				}
			}
		}
		if pc.QueueTimeout != nil {
			pool.QueueTimeout = *pc.QueueTimeout
		}
		if pc.TurnDuration != nil {
			pool.TurnDuration = *pc.TurnDuration
		}
		for _, nu := range members[id] {
			pool.Upstreams = append(pool.Upstreams, nu.ID)
		}

		out = append(out, pool)
	}

	return out
}

// ModelConfig holds the optional settings of one model. Its key is the full name of the model.
type ModelConfig struct {
	Kind            string            `koanf:"kind"              yaml:"kind,omitempty"`
	URL             string            `koanf:"url"               yaml:"url,omitempty"`
	Tags            []string          `koanf:"tags"              yaml:"tags,omitempty"`
	Scores          ModelScores       `koanf:"scores"            yaml:"scores,omitempty"`
	ContextWindow   *int              `koanf:"context_window"    yaml:"context_window,omitempty"`
	MaxOutputTokens *int              `koanf:"max_output_tokens" yaml:"max_output_tokens,omitempty"`
	Memory          ByteSize          `koanf:"memory"            yaml:"memory,omitempty"`
	Capabilities    ModelCapabilities `koanf:"capabilities"      yaml:"capabilities,omitempty"`
}

// PoolConfig configures the limits of upstreams which share memory and compute.
type PoolConfig struct {
	Name                  string         `koanf:"name"                    yaml:"name,omitempty"`
	MaxConcurrentRequests int            `koanf:"max_concurrent_requests" yaml:"max_concurrent_requests,omitempty"` // 0 means no limit
	QueueTimeout          *time.Duration `koanf:"queue_timeout"           yaml:"queue_timeout,omitempty"`
	TurnDuration          *time.Duration `koanf:"turn_duration"           yaml:"turn_duration,omitempty"`
	Memory                ByteSize       `koanf:"memory"                  yaml:"memory,omitempty"`
}

// WithoutDefaults removes the values which apply anyway, so that they are not saved.
func (pc PoolConfig) WithoutDefaults() PoolConfig {
	if pc.QueueTimeout != nil && *pc.QueueTimeout == defaultQueueTimeout {
		pc.QueueTimeout = nil
	}
	if pc.TurnDuration != nil && *pc.TurnDuration == defaultTurnDuration {
		pc.TurnDuration = nil
	}

	return pc
}

// NamedPool is a pool with its default values and upstreams.
type NamedPool struct {
	ID                    string
	Name                  string
	MaxConcurrentRequests int
	QueueTimeout          time.Duration
	TurnDuration          time.Duration
	Memory                ByteSize // 0 when not configured
	Upstreams             []string
}

// UIConfig holds optional display links shown in the admin UI header.
type UIConfig struct {
	DashboardURL     string `koanf:"dashboard_url"`
	ProxyURL         string `koanf:"proxy_url"`
	ModelURLTemplate string `koanf:"model_url_template"`
}

// UpstreamConfig describes one AI server or the API of a provider.
type UpstreamConfig struct {
	Name               string        `koanf:"name"                 yaml:"name,omitempty"`
	Type               string        `koanf:"type"                 yaml:"type,omitempty"`
	URL                string        `koanf:"url"                  yaml:"url,omitempty"`
	APIKey             string        `koanf:"api_key"              yaml:"api_key,omitempty"`
	Pool               string        `koanf:"pool"                 yaml:"pool,omitempty"` // the ID of the upstream when it is empty
	DefaultModelKind   string        `koanf:"default_model_kind"   yaml:"default_model_kind,omitempty"`
	InjectStreamUsage  *bool         `koanf:"inject_stream_usage"  yaml:"inject_stream_usage,omitempty"` // nil means true
	RetryOnStatus      []int         `koanf:"retry_on_status"      yaml:"retry_on_status,omitempty"`     // nil means 507
	HeaderTimeout      time.Duration `koanf:"header_timeout"       yaml:"header_timeout,omitempty"`
	StreamWriteTimeout time.Duration `koanf:"stream_write_timeout" yaml:"stream_write_timeout,omitempty"`

	Models              []string     `koanf:"models"                yaml:"models,omitempty"`                // patterns, empty means all
	DefaultMemberAccess MemberAccess `koanf:"default_member_access" yaml:"default_member_access,omitempty"` // empty means the one in policy
}

// StorageConfig configures embedded SQLite storage for request events.
// Policy state remains in state_file so it is unaffected if the history database is missing or damaged.
type StorageConfig struct {
	Path               string        `koanf:"path"`
	Retention          time.Duration `koanf:"retention"`
	ActivityBufferSize int           `koanf:"activity_buffer_size"`
}

// ParseDuration parses a Go duration string with optional day suffixes (for example "30d" or "1d12h").
func ParseDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, errors.New("duration must not be empty")
	}

	numPart, rest, hasDays := strings.Cut(s, "d")
	if !hasDays {
		return time.ParseDuration(s)
	}

	sign := int64(1)
	if strings.HasPrefix(numPart, "-") {
		sign = -1
		numPart = numPart[1:]
	} else if strings.HasPrefix(numPart, "+") {
		numPart = numPart[1:]
	}

	if numPart == "" {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}

	days, err := strconv.ParseInt(numPart, 10, 64)
	if err != nil || days < 0 {
		return 0, fmt.Errorf("invalid duration %q", raw)
	}

	const dayNs = int64(24 * time.Hour)
	if days > math.MaxInt64/dayNs {
		return 0, fmt.Errorf("duration overflow %q", raw)
	}

	total := days * dayNs
	if rest != "" {
		tail, tailErr := time.ParseDuration(rest)
		if tailErr != nil || tail < 0 {
			return 0, fmt.Errorf("invalid duration %q", raw)
		}

		if total > math.MaxInt64-int64(tail) {
			return 0, fmt.Errorf("duration overflow %q", raw)
		}

		total += int64(tail)
	}

	return time.Duration(sign * total), nil
}

func stringToDurationWithDaysHook() mapstructure.DecodeHookFuncType {
	durType := reflect.TypeFor[time.Duration]()
	return func(from, to reflect.Type, data any) (any, error) {
		if to != durType || from == durType {
			return data, nil
		}

		// Without a unit, a number would be read as nanoseconds.
		if v := reflect.ValueOf(data); (v.CanInt() || v.CanUint() || v.CanFloat()) && !v.IsZero() {
			return nil, fmt.Errorf("duration %v has no unit, use for example \"30s\" or \"5m\"", data)
		}

		if from.Kind() != reflect.String {
			return data, nil
		}

		raw, ok := data.(string)
		if !ok {
			return data, nil
		}

		return ParseDuration(raw)
	}
}

// BudgetConfig defines one rolling active-time budget window. The usage of every User is counted.
type BudgetConfig struct {
	Window        time.Duration `koanf:"window"          yaml:"window,omitempty"`
	MaxActiveTime time.Duration `koanf:"max_active_time" yaml:"max_active_time,omitempty"`
	Enforce       *bool         `koanf:"enforce"         yaml:"enforce,omitempty"` // nil means true
}

// EnforcedFor reports whether the budget blocks Users with the given role, unless an admin changed it for a User.
func (b BudgetConfig) EnforcedFor(role Role) bool {
	return role != RoleAdmin && (b.Enforce == nil || *b.Enforce)
}

// MCPConfig controls the optional Streamable HTTP MCP endpoint on --admin-listen.
type MCPConfig struct {
	Role MCPRole `koanf:"role"`
}

// MCPRole is what MCP clients may do. Each role includes the ones before it. MCP is off without a role.
type MCPRole string

// The roles of MCP clients.
const (
	MCPRoleViewer   MCPRole = "viewer"
	MCPRoleOperator MCPRole = "operator"
	MCPRoleAdmin    MCPRole = "admin"
)

// PolicyConfig holds default policy timings, member model access behavior, and rolling budgets.
type PolicyConfig struct {
	DefaultMemberAccess MemberAccess            `koanf:"default_member_access"`
	MaxUserAPIKeys      int                     `koanf:"max_user_api_keys"`
	Budgets             map[string]BudgetConfig `koanf:"budgets"`
}

// MaxBudgetWindow returns the longest configured budget window, or 0 when no budgets are configured.
func (p PolicyConfig) MaxBudgetWindow() time.Duration {
	var maxW time.Duration
	for _, b := range p.Budgets {
		if b.Window > maxW {
			maxW = b.Window
		}
	}

	return maxW
}

// UserConfig declares one User.
type UserConfig struct {
	Name     string `koanf:"name"`
	Role     Role   `koanf:"role"`
	Identity string `koanf:"identity"` // the value of the trusted header
}

// ClientConfig declares one tool of a User with its own API key.
type ClientConfig struct {
	User       string   `koanf:"user"`
	Key        string   `koanf:"key"`
	ModelKinds []string `koanf:"model_kinds"`
}

// Default returns a Config populated with production-safe defaults.
func Default() Config {
	return Config{
		ProxyListen:          ":8080",
		TrustedAutoProvision: TrustedAutoProvisionDisabled,
		AdminListen:          "127.0.0.1:9090",
		StateFile:            "state.yaml",
		Storage: StorageConfig{
			Retention:          defaultStorageRetention,
			ActivityBufferSize: defaultActivityBufferSize,
		},
		MaxBodyBytes: defaultMaxBodyBytes,
		Policy: PolicyConfig{
			DefaultMemberAccess: MemberAccessDeny,
		},
	}
}

// yamlParser ignores known keys without a value, such as a section with only comments in it. As null, they would
// replace the defaults below them.
type yamlParser struct {
	*yaml.YAML

	defaults map[string]any
}

func newYAMLParser() yamlParser {
	k := koanf.New(".")
	_ = k.Load(structs.Provider(Default(), "koanf"), nil)

	return yamlParser{YAML: yaml.Parser(), defaults: k.Raw()}
}

// Unmarshal parses YAML bytes into a nested map.
func (p yamlParser) Unmarshal(raw []byte) (map[string]any, error) {
	parsed, err := p.YAML.Unmarshal(raw)
	if err != nil {
		return nil, err
	}

	dropEmptyKeys(parsed, p.defaults)

	return parsed, nil
}

func dropEmptyKeys(parsed, defaults map[string]any) {
	for key, def := range defaults {
		value, ok := parsed[key]
		if !ok {
			continue
		}

		if value == nil {
			delete(parsed, key)

			continue
		}

		section, isSection := value.(map[string]any)
		if defSection, ok := def.(map[string]any); ok && isSection {
			dropEmptyKeys(section, defSection)
		}
	}
}

// Load merges defaults, repeatable YAML config files, KAPI_* environment variables,
// and explicitly set CLI flags via koanf/v2, then validates the result.
func Load(configFiles []string, flags *pflag.FlagSet) (Config, error) {
	k := koanf.New(".")

	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return Config{}, fmt.Errorf("load defaults: %w", err)
	}

	for _, path := range configFiles {
		if err := k.Load(file.Provider(path), newYAMLParser()); err != nil {
			return Config{}, fmt.Errorf("load config file %q: %w", path, err)
		}
	}

	if err := k.Load(env.Provider(".", env.Opt{
		Prefix: "KAPI_",
		TransformFunc: func(k, v string) (string, any) {
			if isKubeServiceLinkEnv(k) || k == "KAPI_ADMIN_URL" {
				return "", nil
			}

			key := strings.TrimPrefix(k, "KAPI_")
			key = strings.ToLower(key)
			key = strings.ReplaceAll(key, "__", ".")

			return key, v
		},
	}), nil); err != nil {
		return Config{}, fmt.Errorf("load environment: %w", err)
	}

	if flags != nil {
		cb := func(key string, val string) (string, any) {
			if key == "config" || key == "demo" {
				return "", nil
			}

			return strings.ReplaceAll(key, "-", "_"), val
		}

		if err := k.Load(posflag.ProviderWithValue(flags, ".", k, cb), nil); err != nil {
			return Config{}, fmt.Errorf("load flags: %w", err)
		}
	}

	return unmarshalAndValidate(k)
}

// LoadBytes parses raw YAML bytes on top of defaults for testing and fuzzing.
func LoadBytes(raw []byte) (Config, error) {
	k := koanf.New(".")

	if err := k.Load(structs.Provider(Default(), "koanf"), nil); err != nil {
		return Config{}, fmt.Errorf("load defaults: %w", err)
	}

	if err := k.Load(rawbytes.Provider(raw), newYAMLParser()); err != nil {
		return Config{}, fmt.Errorf("parse yaml: %w", err)
	}

	return unmarshalAndValidate(k)
}

func unmarshalAndValidate(k *koanf.Koanf) (Config, error) {
	if err := checkRemovedKeys(k.Raw()); err != nil {
		return Config{}, err
	}

	var cfg Config

	err := k.UnmarshalWithConf("", &cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			Result:           &cfg,
			ErrorUnused:      true,
			WeaklyTypedInput: true,
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				stringToDurationWithDaysHook(),
				stringToByteSizeHook(),
				commaStringToSliceHook(),
			),
		},
	})
	if err != nil {
		return Config{}, fmt.Errorf("unmarshal config: %w", err)
	}

	cfg.ProxyListen = strings.TrimSpace(cfg.ProxyListen)
	cfg.TrustedProxyListen = strings.TrimSpace(cfg.TrustedProxyListen)
	cfg.TrustedHeader = strings.TrimSpace(cfg.TrustedHeader)
	cfg.TrustedNameHeader = strings.TrimSpace(cfg.TrustedNameHeader)
	cfg.TrustedAutoProvision = strings.ToLower(strings.TrimSpace(cfg.TrustedAutoProvision))
	if cfg.TrustedAutoProvision == "" {
		cfg.TrustedAutoProvision = TrustedAutoProvisionDisabled
	}
	cfg.AdminListen = strings.TrimSpace(cfg.AdminListen)
	cfg.Storage.Path = strings.TrimSpace(cfg.Storage.Path)
	for i, host := range cfg.AdminHosts {
		cfg.AdminHosts[i] = strings.ToLower(strings.TrimSpace(host))
	}
	cfg.MCP.Role = MCPRole(strings.ToLower(strings.TrimSpace(string(cfg.MCP.Role))))
	cfg.UI.ModelURLTemplate = strings.TrimSpace(cfg.UI.ModelURLTemplate)

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

// checkRemovedKeys names the replacement of a key which older versions had.
func checkRemovedKeys(raw map[string]any) error {
	removed := func(old, replacement string) error {
		return fmt.Errorf("%s was replaced by %s, see docs/CONFIGURE.md", old, replacement)
	}

	if _, ok := raw["upstream"]; ok {
		return removed(
			"upstream",
			"an entry in upstreams, with its limits in pools. Model names without an upstream need default_upstreams",
		)
	}
	if _, ok := raw["groups"]; ok {
		return removed("groups", "pools")
	}
	if policy, ok := raw["policy"].(map[string]any); ok && policy["activity_buffer_size"] != nil {
		return removed("policy.activity_buffer_size", "storage.activity_buffer_size")
	}
	if mcp, ok := raw["mcp"].(map[string]any); ok && mcp["mode"] != nil {
		return removed("mcp.mode", "mcp.role (viewer for read_only, operator for read_write, no role for disabled)")
	}

	for _, k := range []struct{ section, key, replacement string }{
		{"upstreams", "group", "upstreams.%s.pool"},
		{"clients", "identity", "users.<id>.identity of the user of client %s"},
		{"models", "upstream", "the key models.<upstream>/%s"},
	} {
		entries, _ := raw[k.section].(map[string]any)
		for _, id := range slices.Sorted(maps.Keys(entries)) {
			if entry, ok := entries[id].(map[string]any); ok && entry[k.key] != nil {
				return removed(k.section+"."+id+"."+k.key, fmt.Sprintf(k.replacement, id))
			}
		}
	}

	return nil
}

func commaStringToSliceHook() mapstructure.DecodeHookFuncType {
	return func(from, to reflect.Type, data any) (any, error) {
		if from.Kind() != reflect.String || to.Kind() != reflect.Slice {
			return data, nil
		}

		raw, ok := data.(string)
		if !ok || strings.TrimSpace(raw) == "" {
			return []string{}, nil
		}

		parts := strings.Split(raw, ",")
		for i := range parts {
			parts[i] = strings.TrimSpace(parts[i])
		}

		return parts, nil
	}
}

// isKubeServiceLinkEnv matches environment variables Kubernetes auto-injects for Services
// named kapi or kapi-* (for example KAPI_SERVICE_HOST, KAPI_PORT_8080_TCP_ADDR).
func isKubeServiceLinkEnv(name string) bool {
	if !strings.HasPrefix(name, "KAPI_") {
		return false
	}

	if strings.Contains(name, "__") {
		return false
	}

	return strings.HasSuffix(name, "_SERVICE_HOST") ||
		strings.HasSuffix(name, "_SERVICE_PORT") ||
		strings.Contains(name, "_SERVICE_PORT_") ||
		strings.HasSuffix(name, "_PORT") ||
		strings.Contains(name, "_PORT_")
}

// Validate checks all structural, security, and naming invariants of Config.
func (c Config) Validate() error {
	if strings.TrimSpace(c.ProxyListen) == "" {
		return errors.New("proxy_listen must not be empty")
	}

	if strings.TrimSpace(c.AdminListen) == "" {
		return errors.New("admin_listen must not be empty")
	}

	for _, host := range c.AdminHosts {
		if host == "" || strings.ContainsAny(host, ":/*") {
			return fmt.Errorf("admin_hosts: %q must be a host name without scheme, port or wildcard", host)
		}
	}

	if c.ProxyListen == c.AdminListen {
		return errors.New("proxy_listen and admin_listen must be distinct")
	}

	if err := c.validateTrustedHeader(); err != nil {
		return err
	}

	if err := c.validateStorage(); err != nil {
		return err
	}

	if err := c.validateUpstreams(); err != nil {
		return err
	}

	if err := c.validatePolicy(); err != nil {
		return err
	}

	if err := c.validateUI(); err != nil {
		return err
	}

	if err := c.validateModels(); err != nil {
		return err
	}

	if err := c.validateUsersAndClients(); err != nil {
		return err
	}

	return nil
}

func (c Config) validateStorage() error {
	if c.Storage.ActivityBufferSize < 0 || c.Storage.ActivityBufferSize > maxActivityBufferSize {
		return fmt.Errorf("storage.activity_buffer_size must be between 0 and %d", maxActivityBufferSize)
	}

	if c.Storage.Retention < 0 {
		return errors.New("storage.retention must not be negative")
	}

	path := strings.TrimSpace(c.Storage.Path)
	state := strings.TrimSpace(c.StateFile)
	if path != "" && path != ":memory:" && state != "" && filepath.Clean(path) == filepath.Clean(state) {
		return errors.New("storage.path and state_file must be distinct")
	}

	return nil
}

func (c Config) validateUI() error {
	if err := validateOptionalHTTPURL("ui.dashboard_url", c.UI.DashboardURL); err != nil {
		return err
	}

	if err := validateOptionalHTTPURL("ui.proxy_url", c.UI.ProxyURL); err != nil {
		return err
	}

	if c.UI.ModelURLTemplate != "" {
		sample := strings.ReplaceAll(c.UI.ModelURLTemplate, "{{.ID}}", "sample-model")
		sample = strings.ReplaceAll(sample, "{id}", "sample-model")
		if err := validateOptionalHTTPURL("ui.model_url_template", sample); err != nil {
			return err
		}
	}

	return nil
}

const (
	maxModelTags   = 6
	maxModelTagLen = 24
	maxScoreSource = 60
	maxModelScore  = 100
)

func (c Config) validateModels() error {
	for id, mc := range c.Models {
		upstreamID, name := SplitModelID(id)
		if _, ok := c.Upstreams[upstreamID]; !ok || name == "" {
			return fmt.Errorf("models.%s: the key must be <upstream>/<model>, with an upstream from upstreams", id)
		}

		checked, err := CheckModel(id, mc)
		if err != nil {
			return err
		}

		c.Models[id] = checked
	}

	return nil
}

// CheckModel returns the details of a model in their normal form.
func CheckModel(id string, mc ModelConfig) (ModelConfig, error) {
	if err := validateOptionalHTTPURL(fmt.Sprintf("models.%s.url", id), mc.URL); err != nil {
		return mc, err
	}

	err := validateModelMetadata(id, &mc)

	return mc, err
}

func validateModelMetadata(id string, mc *ModelConfig) error {
	if kind := strings.TrimSpace(mc.Kind); kind != "" {
		norm := NormalizeModelKind(kind)
		if norm == "" {
			return fmt.Errorf(
				"models.%s.kind %q must be one of chat, embedding, image, audio, rerank, decision",
				id,
				kind,
			)
		}

		mc.Kind = norm
	} else {
		mc.Kind = ""
	}

	if err := validateOptionalScore(fmt.Sprintf("models.%s.scores.overall", id), mc.Scores.Overall); err != nil {
		return err
	}

	if err := validateOptionalScore(fmt.Sprintf("models.%s.scores.coding", id), mc.Scores.Coding); err != nil {
		return err
	}

	if err := validateOptionalScore(fmt.Sprintf("models.%s.scores.general", id), mc.Scores.General); err != nil {
		return err
	}

	if mc.ContextWindow != nil && *mc.ContextWindow <= 0 {
		return fmt.Errorf("models.%s.context_window must be positive", id)
	}

	if mc.MaxOutputTokens != nil && *mc.MaxOutputTokens <= 0 {
		return fmt.Errorf("models.%s.max_output_tokens must be positive", id)
	}

	if mc.ContextWindow != nil && mc.MaxOutputTokens != nil && *mc.MaxOutputTokens > *mc.ContextWindow {
		return fmt.Errorf(
			"models.%s.max_output_tokens (%d) must not exceed context_window (%d)",
			id,
			*mc.MaxOutputTokens,
			*mc.ContextWindow,
		)
	}

	mc.Scores.Source = strings.TrimSpace(mc.Scores.Source)
	if len([]rune(mc.Scores.Source)) > maxScoreSource {
		return fmt.Errorf("models.%s.scores.source must be at most %d characters", id, maxScoreSource)
	}

	mc.Scores.URL = strings.TrimSpace(mc.Scores.URL)
	if err := validateOptionalHTTPURL(fmt.Sprintf("models.%s.scores.url", id), mc.Scores.URL); err != nil {
		return err
	}

	if len(mc.Tags) > maxModelTags {
		return fmt.Errorf("models.%s.tags must have at most %d entries", id, maxModelTags)
	}

	mc.Tags = slices.Clone(mc.Tags) // a running engine can use the same slice
	for i, raw := range mc.Tags {
		tag := strings.TrimSpace(raw)
		if tag == "" {
			return fmt.Errorf("models.%s.tags[%d] must not be empty", id, i)
		}

		if len([]rune(tag)) > maxModelTagLen {
			return fmt.Errorf("models.%s.tags[%d] must be at most %d characters", id, i, maxModelTagLen)
		}

		mc.Tags[i] = tag
	}

	return nil
}

func validateOptionalScore(field string, v *int) error {
	if v == nil {
		return nil
	}

	if *v < 0 || *v > maxModelScore {
		return fmt.Errorf("%s must be between 0 and %d", field, maxModelScore)
	}

	return nil
}

// RedactURL replaces any userinfo (including username-only tokens) with a fixed marker
// and strips query parameters and fragments from an HTTP URL.
func RedactURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "[invalid-url]"
	}

	if parsed.User != nil {
		parsed.User = url.User("redacted")
	}
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""

	return parsed.String()
}

// RedactURLKeepQuery replaces any userinfo (including username-only tokens) with a fixed marker
// while preserving query parameters, fragments, and model template placeholders.
func RedactURLKeepQuery(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}

	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "[invalid-url]"
	}

	if parsed.User == nil {
		return trimmed
	}

	parsed.User = url.User("redacted")
	redacted := parsed.String()
	redacted = strings.ReplaceAll(redacted, "%7Bid%7D", "{id}")
	redacted = strings.ReplaceAll(redacted, "%7B%7B.ID%7D%7D", "{{.ID}}")

	return redacted
}

func validateOptionalHTTPURL(field, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}

	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s %q must be a valid http or https URL", field, RedactURL(raw))
	}

	return nil
}

// NamedUpstream is an upstream with its ID and default values.
type NamedUpstream struct {
	ID     string
	Config UpstreamConfig
}

// ResolvedUpstreams returns all upstreams sorted by ID, with the default values.
func (c Config) ResolvedUpstreams() []NamedUpstream {
	out := make([]NamedUpstream, 0, len(c.Upstreams))
	for _, id := range slices.Sorted(maps.Keys(c.Upstreams)) {
		uc := c.Upstreams[id]
		uc.Name = cmp.Or(uc.Name, id)
		uc.Pool = cmp.Or(uc.Pool, id)
		uc.HeaderTimeout = cmp.Or(uc.HeaderTimeout, defaultHeaderTimeout)
		uc.StreamWriteTimeout = cmp.Or(uc.StreamWriteTimeout, defaultStreamWriteTimeout)
		if uc.InjectStreamUsage == nil {
			uc.InjectStreamUsage = new(true)
		}
		if uc.RetryOnStatus == nil {
			uc.RetryOnStatus = []int{http.StatusInsufficientStorage}
		}

		out = append(out, NamedUpstream{ID: id, Config: uc})
	}

	return out
}

func (c Config) validateUpstreams() error {
	if c.MaxBodyBytes <= 0 {
		return errors.New("max_body_bytes must be positive")
	}

	for id, uc := range c.Upstreams {
		validated, err := CheckUpstream(id, uc)
		if err != nil {
			return err
		}

		c.Upstreams[id] = validated
	}

	for i, id := range c.DefaultUpstreams {
		if _, ok := c.Upstreams[id]; !ok {
			return fmt.Errorf("default_upstreams: %q is not in upstreams", id)
		}
		if slices.Contains(c.DefaultUpstreams[:i], id) {
			return fmt.Errorf("default_upstreams: %q is listed twice", id)
		}
	}

	return c.validatePools()
}

// CheckUpstream returns an upstream in its normal form.
func CheckUpstream(id string, uc UpstreamConfig) (UpstreamConfig, error) {
	if !idPattern.MatchString(id) {
		return uc, fmt.Errorf("upstreams.%s: id must match %s", id, idPattern.String())
	}

	uc.Name = strings.TrimSpace(uc.Name)
	uc.Type = strings.ToLower(strings.TrimSpace(uc.Type))
	uc.URL = strings.TrimSpace(uc.URL)
	uc.Pool = strings.ToLower(strings.TrimSpace(uc.Pool))

	if uc.Type != "" && !isValidUpstreamType(uc.Type) {
		return uc, fmt.Errorf(
			"upstreams.%s.type %q must be one of %s",
			id,
			uc.Type,
			strings.Join(UpstreamTypes(), ", "),
		)
	}

	models, err := normalizeModelPatterns(uc.Models)
	if err != nil {
		return uc, fmt.Errorf("upstreams.%s.models: %w", id, err)
	}
	uc.Models = models

	if a := uc.DefaultMemberAccess; a != "" && a != MemberAccessAllow && a != MemberAccessDeny {
		return uc, fmt.Errorf(
			"upstreams.%s.default_member_access must be %q or %q", id, MemberAccessAllow, MemberAccessDeny,
		)
	}

	if raw := strings.TrimSpace(uc.DefaultModelKind); raw != "" {
		uc.DefaultModelKind = NormalizeModelKind(raw)
		if uc.DefaultModelKind == "" {
			return uc, fmt.Errorf(
				"upstreams.%s.default_model_kind %q must be one of chat, embedding, image, audio, rerank, decision",
				id,
				raw,
			)
		}
	}

	uc.URL = cmp.Or(uc.URL, providerURLs[uc.Type])
	if uc.URL == "" {
		return uc, fmt.Errorf("upstreams.%s.url is required", id)
	}

	if err := validateOptionalHTTPURL("upstreams."+id+".url", uc.URL); err != nil {
		return uc, err
	}
	if strings.ContainsAny(uc.URL, "?#") { // kapi adds paths such as /models at the end
		return uc, fmt.Errorf("upstreams.%s.url must not contain ? or #", id)
	}

	if uc.HeaderTimeout < 0 {
		return uc, fmt.Errorf("upstreams.%s.header_timeout must not be negative", id)
	}

	if uc.StreamWriteTimeout < 0 {
		return uc, fmt.Errorf("upstreams.%s.stream_write_timeout must not be negative", id)
	}

	for _, status := range uc.RetryOnStatus {
		if status < 400 || status > 599 {
			return uc, fmt.Errorf("upstreams.%s.retry_on_status contains invalid HTTP status %d", id, status)
		}
	}

	return uc, nil
}

func (c Config) validatePools() error {
	used := make(map[string]bool)
	for _, nu := range c.ResolvedUpstreams() {
		id := nu.Config.Pool
		if _, declared := c.Pools[id]; !declared && id != nu.ID {
			return fmt.Errorf("upstreams.%s.pool %q is not declared in pools", nu.ID, id)
		}
		used[id] = true
	}

	for id, pc := range c.Pools {
		checked, err := CheckPool(id, pc)
		if err != nil {
			return err
		}
		if !used[id] {
			return fmt.Errorf("pools.%s is not used by any upstream", id)
		}
		c.Pools[id] = checked
	}

	return nil
}

// CheckPool returns a pool in its normal form.
func CheckPool(id string, pc PoolConfig) (PoolConfig, error) {
	if !idPattern.MatchString(id) {
		return pc, fmt.Errorf("pools.%s: id must match %s", id, idPattern.String())
	}
	if pc.MaxConcurrentRequests < 0 {
		return pc, fmt.Errorf("pools.%s.max_concurrent_requests must not be negative", id)
	}
	if pc.QueueTimeout != nil && *pc.QueueTimeout < 0 {
		return pc, fmt.Errorf("pools.%s.queue_timeout must not be negative", id)
	}
	if pc.TurnDuration != nil && *pc.TurnDuration <= 0 {
		return pc, fmt.Errorf("pools.%s.turn_duration must be positive", id)
	}
	if pc.Memory < 0 {
		return pc, fmt.Errorf("pools.%s.memory must not be negative", id)
	}
	pc.Name = strings.TrimSpace(pc.Name)

	return pc, nil
}

func (c Config) validatePolicy() error {
	if c.Policy.DefaultMemberAccess != MemberAccessAllow && c.Policy.DefaultMemberAccess != MemberAccessDeny {
		return fmt.Errorf("policy.default_member_access must be %q or %q", MemberAccessAllow, MemberAccessDeny)
	}

	for id, b := range c.Policy.Budgets {
		if err := c.CheckBudget(id, b); err != nil {
			return err
		}
	}

	if c.Policy.MaxUserAPIKeys < 0 {
		return errors.New("policy.max_user_api_keys must not be negative")
	}

	switch c.MCP.Role {
	case "", MCPRoleViewer, MCPRoleOperator, MCPRoleAdmin:
	default:
		return fmt.Errorf(
			"mcp.role must be %q, %q or %q (got %q)", MCPRoleViewer, MCPRoleOperator, MCPRoleAdmin, c.MCP.Role,
		)
	}

	return nil
}

// CheckBudget reports what is wrong with a budget. The history must be at least as long as its window.
func (c Config) CheckBudget(id string, b BudgetConfig) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("policy.budgets.%s: id must match %s", id, idPattern.String())
	}

	if b.Window < time.Minute || b.Window%time.Minute != 0 {
		return fmt.Errorf("policy.budgets.%s.window must be a whole number of minutes (at least 1m)", id)
	}

	if b.MaxActiveTime <= 0 {
		return fmt.Errorf("policy.budgets.%s.max_active_time must be positive", id)
	}

	path := strings.TrimSpace(c.Storage.Path)
	if path != "" && path != ":memory:" && c.Storage.Retention > 0 && c.Storage.Retention < b.Window {
		return fmt.Errorf(
			"storage.retention (%s) must be at least the longest policy.budgets window (%s) when using disk storage",
			c.Storage.Retention,
			b.Window,
		)
	}

	return nil
}

func (c Config) validateUsersAndClients() error {
	if err := c.validateUsers(); err != nil {
		return err
	}

	return c.validateClients()
}

func (c Config) validateUsers() error {
	seenNames := make(map[string]string, len(c.Users))
	seenIdentities := make(map[string]string, len(c.Users))

	for id, u := range c.Users {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("user id %q must match %s", id, idPattern.String())
		}

		name := strings.TrimSpace(u.Name)
		if name == "" {
			return fmt.Errorf("user %q must have a non-empty name", id)
		}

		nameKey := strings.ToLower(name)
		if prev, exists := seenNames[nameKey]; exists {
			return fmt.Errorf("user name %q is duplicated by %q and %q", name, prev, id)
		}

		seenNames[nameKey] = id

		if u.Role != RoleAdmin && u.Role != RoleMember {
			return fmt.Errorf("user %q has invalid role %q (must be %q or %q)", id, u.Role, RoleAdmin, RoleMember)
		}

		u.Identity = strings.TrimSpace(u.Identity)
		c.Users[id] = u
		if u.Identity == "" {
			continue
		}

		if strings.TrimSpace(c.TrustedProxyListen) == "" {
			return fmt.Errorf("users.%s.identity requires trusted_proxy_listen", id)
		}

		norm := strings.ToLower(u.Identity)
		if prev, exists := seenIdentities[norm]; exists {
			return fmt.Errorf("user %q has the same identity as %q", id, prev)
		}

		seenIdentities[norm] = id
	}

	return nil
}

// TrustedClientID is the ID of the client which counts the requests with the sign-in identity of a user.
func TrustedClientID(userID string) string {
	return userID + "_trusted"
}

func (c Config) validateClients() error {
	for id, u := range c.Users {
		if u.Identity == "" {
			continue
		}

		if _, exists := c.Clients[TrustedClientID(id)]; exists {
			return fmt.Errorf(
				"client %q must have another id, this one is for the requests with the identity of user %q",
				TrustedClientID(id),
				id,
			)
		}
	}

	seenKeys := make(map[string]string, len(c.Clients))

	for id, cl := range c.Clients {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("client id %q must match %s", id, idPattern.String())
		}

		if _, ok := c.Users[cl.User]; !ok {
			return fmt.Errorf("client %q references unknown user %q", id, cl.User)
		}

		key := strings.TrimSpace(cl.Key)
		if key == "" {
			return fmt.Errorf("client %q must have a key", id)
		}

		if prev, exists := seenKeys[key]; exists {
			return fmt.Errorf("client %q shares a duplicate key with %q", id, prev)
		}

		seenKeys[key] = id

		kinds, err := normalizeClientModelKinds(id, cl.ModelKinds)
		if err != nil {
			return err
		}
		cl.ModelKinds = kinds
		c.Clients[id] = cl
	}

	return nil
}

func normalizeClientModelKinds(clientID string, raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}

	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		norm := NormalizeModelKind(trimmed)
		if norm == "" {
			return nil, fmt.Errorf(
				"clients.%s.model_kinds: unsupported kind %q (must be one of chat, embedding, image, audio, rerank, decision)",
				clientID,
				entry,
			)
		}

		out = append(out, norm)
	}

	slices.Sort(out)
	out = slices.Compact(out)

	return out, nil
}

func (c Config) validateTrustedHeader() error {
	listen := strings.TrimSpace(c.TrustedProxyListen)
	header := strings.TrimSpace(c.TrustedHeader)
	nameHeader := strings.TrimSpace(c.TrustedNameHeader)
	autoProvision := strings.ToLower(strings.TrimSpace(c.TrustedAutoProvision))

	switch autoProvision {
	case "", TrustedAutoProvisionDisabled, TrustedAutoProvisionAllow, TrustedAutoProvisionPaused:
	default:
		return fmt.Errorf(
			"trusted_auto_provision must be %q, %q, or %q (got %q)",
			TrustedAutoProvisionDisabled,
			TrustedAutoProvisionAllow,
			TrustedAutoProvisionPaused,
			c.TrustedAutoProvision,
		)
	}

	if listen == "" && header == "" {
		if autoProvision != "" && autoProvision != TrustedAutoProvisionDisabled {
			return errors.New("trusted_auto_provision requires trusted_proxy_listen and trusted_header")
		}

		if nameHeader != "" {
			return errors.New("trusted_name_header requires trusted_proxy_listen and trusted_header")
		}

		return nil
	}

	if listen == "" || header == "" {
		return errors.New("trusted_proxy_listen and trusted_header must both be set or both be empty")
	}

	if listen == strings.TrimSpace(c.ProxyListen) {
		return errors.New("trusted_proxy_listen and proxy_listen must be distinct")
	}

	if listen == strings.TrimSpace(c.AdminListen) {
		return errors.New("trusted_proxy_listen and admin_listen must be distinct")
	}

	if !isValidHeaderName(header) {
		return fmt.Errorf("trusted_header %q is not a valid HTTP header name", header)
	}

	if isDisallowedTrustedHeader(header) {
		return fmt.Errorf("trusted_header %q is not allowed as an identity header", header)
	}

	if nameHeader != "" {
		if !isValidHeaderName(nameHeader) {
			return fmt.Errorf("trusted_name_header %q is not a valid HTTP header name", nameHeader)
		}

		if isDisallowedTrustedHeader(nameHeader) {
			return fmt.Errorf("trusted_name_header %q is not allowed as a display name header", nameHeader)
		}

		if strings.EqualFold(nameHeader, header) {
			return errors.New("trusted_name_header and trusted_header must be distinct")
		}
	}

	return nil
}

func isValidHeaderName(name string) bool {
	if name == "" {
		return false
	}

	for i := range len(name) {
		ch := name[i]
		if !isHTTPHeaderTchar(ch) {
			return false
		}
	}

	return true
}

func isHTTPHeaderTchar(ch byte) bool {
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') {
		return true
	}

	switch ch {
	case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
		return true
	default:
		return false
	}
}

func isDisallowedTrustedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization",
		"x-api-key",
		"host",
		"content-length",
		"content-type",
		"transfer-encoding",
		"connection",
		"keep-alive",
		"proxy-authenticate",
		"proxy-authorization",
		"te",
		"trailer",
		"upgrade",
		"cookie":
		return true
	default:
		return false
	}
}

// SortedUserIDs returns configured user IDs ordered with admins first, then alphabetically.
func (c Config) SortedUserIDs() []string {
	ids := make([]string, 0, len(c.Users))
	for id := range c.Users {
		ids = append(ids, id)
	}

	slices.SortFunc(ids, func(a, b string) int {
		ua, ub := c.Users[a], c.Users[b]
		if ua.Role != ub.Role {
			if ua.Role == RoleAdmin {
				return -1
			}

			return 1
		}

		return strings.Compare(a, b)
	})

	return ids
}
