package config

import (
	"errors"
	"fmt"
	"math"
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
	ProxyListen          string                         `koanf:"proxy_listen"`
	TrustedProxyListen   string                         `koanf:"trusted_proxy_listen"`
	TrustedHeader        string                         `koanf:"trusted_header"`
	TrustedNameHeader    string                         `koanf:"trusted_name_header"`
	TrustedAutoProvision string                         `koanf:"trusted_auto_provision"`
	AdminListen          string                         `koanf:"admin_listen"`
	StateFile            string                         `koanf:"state_file"`
	Storage              StorageConfig                  `koanf:"storage"`
	MCP                  MCPConfig                      `koanf:"mcp"`
	Upstream             UpstreamConfig                 `koanf:"upstream"`
	Upstreams            map[string]NamedUpstreamConfig `koanf:"upstreams"`
	Groups               map[string]GroupConfig         `koanf:"groups"`
	Policy               PolicyConfig                   `koanf:"policy"`
	UI                   UIConfig                       `koanf:"ui"`
	Users                map[string]UserConfig          `koanf:"users"`
	Clients              map[string]ClientConfig        `koanf:"clients"`
	Models               map[string]ModelConfig         `koanf:"models"`
}

// ModelScores holds optional 0-100 capability and benchmark scores for display.
type ModelScores struct {
	Overall *int   `json:"overall,omitempty" koanf:"overall"`
	Coding  *int   `json:"coding,omitempty"  koanf:"coding"`
	General *int   `json:"general,omitempty" koanf:"general"`
	Source  string `json:"source,omitempty"  koanf:"source"`
	URL     string `json:"url,omitempty"     koanf:"url"`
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
	Tools     *bool `json:"tools,omitempty"     koanf:"tools"`
	Reasoning *bool `json:"reasoning,omitempty" koanf:"reasoning"`
	Vision    *bool `json:"vision,omitempty"    koanf:"vision"`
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

func normalizeGroupID(raw string) string {
	g := strings.ToLower(strings.TrimSpace(raw))
	if g == "" {
		return "default"
	}

	return g
}

// ResolvedGroups returns all active contention groups in deterministic order:
// "default" first when present, followed by sorted group IDs.
func (c Config) ResolvedGroups() []NamedGroup {
	members := make(map[string][]string)
	for _, nu := range c.ResolvedUpstreams() {
		gid := normalizeGroupID(nu.Config.Group)
		members[gid] = append(members[gid], nu.ID)
	}
	if len(members) == 0 {
		return nil
	}

	ids := make([]string, 0, len(members))
	for id := range members {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		if a == "default" {
			return -1
		}
		if b == "default" {
			return 1
		}

		return strings.Compare(a, b)
	})

	out := make([]NamedGroup, 0, len(ids))
	for _, id := range ids {
		gc := c.Groups[id]
		name := strings.TrimSpace(gc.Name)
		if name == "" {
			if id == "default" && len(ids) == 1 && strings.TrimSpace(c.Upstream.Name) != "" {
				name = strings.TrimSpace(c.Upstream.Name)
			} else {
				name = id
			}
		}

		maxConc := c.Upstream.MaxConcurrentRequests
		if gc.MaxConcurrentRequests != nil {
			maxConc = *gc.MaxConcurrentRequests
		}

		queueTimeout := c.Upstream.QueueTimeout
		if gc.QueueTimeout != nil {
			queueTimeout = *gc.QueueTimeout
		}

		turnDuration := defaultTurnDuration
		if gc.TurnDuration != nil {
			turnDuration = *gc.TurnDuration
		}

		out = append(out, NamedGroup{
			ID:                    id,
			Name:                  name,
			MaxConcurrentRequests: maxConc,
			QueueTimeout:          queueTimeout,
			TurnDuration:          turnDuration,
			Memory:                gc.Memory,
			Upstreams:             members[id],
		})
	}

	return out
}

// IsMultiGroup reports whether the configuration defines more than one contention group.
func (c Config) IsMultiGroup() bool {
	return len(c.ResolvedGroups()) > 1
}

// ModelConfig holds optional per-model display, routing pin, and client-setup metadata.
type ModelConfig struct {
	Kind            string            `koanf:"kind"`
	Upstream        string            `koanf:"upstream"`
	URL             string            `koanf:"url"`
	Tags            []string          `koanf:"tags"`
	Scores          ModelScores       `koanf:"scores"`
	ContextWindow   *int              `koanf:"context_window"`
	MaxOutputTokens *int              `koanf:"max_output_tokens"`
	Memory          ByteSize          `koanf:"memory"`
	Capabilities    ModelCapabilities `koanf:"capabilities"`
}

// GroupConfig configures a shared hardware contention boundary for one or more upstreams.
type GroupConfig struct {
	Name                  string         `koanf:"name"`
	MaxConcurrentRequests *int           `koanf:"max_concurrent_requests"`
	QueueTimeout          *time.Duration `koanf:"queue_timeout"`
	TurnDuration          *time.Duration `koanf:"turn_duration"`
	Memory                ByteSize       `koanf:"memory"`
}

// NamedGroup is a resolved contention group with its effective limits and member upstream IDs.
type NamedGroup struct {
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

// NamedUpstreamConfig describes an additional upstream sharing hardware, the queue, and limits
// within its contention group (defaulting to "default").
type NamedUpstreamConfig struct {
	Name               string        `koanf:"name"`
	Type               string        `koanf:"type"`
	URL                string        `koanf:"url"`
	APIKey             string        `koanf:"api_key"`
	Group              string        `koanf:"group"`
	DefaultModelKind   string        `koanf:"default_model_kind"`
	InjectStreamUsage  *bool         `koanf:"inject_stream_usage"`
	RetryOnStatus      []int         `koanf:"retry_on_status"`
	HeaderTimeout      time.Duration `koanf:"header_timeout"`
	StreamWriteTimeout time.Duration `koanf:"stream_write_timeout"`
}

// UpstreamConfig describes the OpenAI-compatible inference server behind kapi.
type UpstreamConfig struct {
	Name                  string        `koanf:"name"`
	Type                  string        `koanf:"type"`
	URL                   string        `koanf:"url"`
	APIKey                string        `koanf:"api_key"`
	Group                 string        `koanf:"group"`
	DefaultModelKind      string        `koanf:"default_model_kind"`
	InjectStreamUsage     bool          `koanf:"inject_stream_usage"`
	StripModelPrefixes    []string      `koanf:"strip_model_prefixes"`
	RetryOnStatus         []int         `koanf:"retry_on_status"`
	HeaderTimeout         time.Duration `koanf:"header_timeout"`
	StreamWriteTimeout    time.Duration `koanf:"stream_write_timeout"`
	MaxBodyBytes          int64         `koanf:"max_body_bytes"`
	MaxConcurrentRequests int           `koanf:"max_concurrent_requests"`
	QueueTimeout          time.Duration `koanf:"queue_timeout"`
}

// StorageConfig configures embedded SQLite storage for request events.
// Policy state remains in state_file so it is unaffected if the history database is missing or damaged.
type StorageConfig struct {
	Path      string        `koanf:"path"`
	Retention time.Duration `koanf:"retention"`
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
	Window        time.Duration `koanf:"window"`
	MaxActiveTime time.Duration `koanf:"max_active_time"`
	Enforce       *bool         `koanf:"enforce"` // nil means true
}

// EnforcedFor reports whether the budget blocks Users with the given role, unless an admin changed it for a User.
func (b BudgetConfig) EnforcedFor(role Role) bool {
	return role != RoleAdmin && (b.Enforce == nil || *b.Enforce)
}

// MCPConfig controls the optional Streamable HTTP MCP endpoint on --admin-listen.
type MCPConfig struct {
	Mode string `koanf:"mode"`
}

// MCP mode constants.
const (
	MCPModeDisabled  = "disabled"
	MCPModeReadOnly  = "read_only"
	MCPModeReadWrite = "read_write"
)

// PolicyConfig holds default policy timings, member model access behavior, and rolling budgets.
type PolicyConfig struct {
	DefaultMemberAccess MemberAccess            `koanf:"default_member_access"`
	MaxUserAPIKeys      int                     `koanf:"max_user_api_keys"`
	ActivityBufferSize  int                     `koanf:"activity_buffer_size"`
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
	Name string `koanf:"name"`
	Role Role   `koanf:"role"`
}

// ClientConfig declares one authenticated caller belonging to a User.
type ClientConfig struct {
	User       string   `koanf:"user"`
	Key        string   `koanf:"key"`
	Identity   string   `koanf:"identity"`
	ModelKinds []string `koanf:"model_kinds"`
}

// Default returns a Config populated with production-safe defaults.
func Default() Config {
	return Config{
		ProxyListen:          ":8080",
		TrustedAutoProvision: TrustedAutoProvisionDisabled,
		AdminListen:          ":9090",
		StateFile:            "state.yaml",
		Storage: StorageConfig{
			Retention: defaultStorageRetention,
		},
		MCP: MCPConfig{
			Mode: MCPModeDisabled,
		},
		Upstream: UpstreamConfig{
			InjectStreamUsage:  true,
			RetryOnStatus:      []int{507},
			HeaderTimeout:      defaultHeaderTimeout,
			StreamWriteTimeout: defaultStreamWriteTimeout,
			MaxBodyBytes:       defaultMaxBodyBytes,
			QueueTimeout:       defaultQueueTimeout,
		},
		Policy: PolicyConfig{
			DefaultMemberAccess: MemberAccessDeny,
			ActivityBufferSize:  defaultActivityBufferSize,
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
	cfg.MCP.Mode = strings.ToLower(strings.TrimSpace(cfg.MCP.Mode))
	if cfg.MCP.Mode == "" {
		cfg.MCP.Mode = MCPModeDisabled
	}
	cfg.Upstream.Name = strings.TrimSpace(cfg.Upstream.Name)
	cfg.Upstream.Type = strings.ToLower(strings.TrimSpace(cfg.Upstream.Type))
	if norm := NormalizeModelKind(cfg.Upstream.DefaultModelKind); norm != "" {
		cfg.Upstream.DefaultModelKind = norm
	} else {
		cfg.Upstream.DefaultModelKind = strings.TrimSpace(cfg.Upstream.DefaultModelKind)
	}
	cfg.UI.ModelURLTemplate = strings.TrimSpace(cfg.UI.ModelURLTemplate)

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}

	return cfg, nil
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

	if c.ProxyListen == c.AdminListen {
		return errors.New("proxy_listen and admin_listen must be distinct")
	}

	if err := c.validateTrustedHeader(); err != nil {
		return err
	}

	if err := c.validateStorage(); err != nil {
		return err
	}

	if err := c.validateUpstream(); err != nil {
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
	knownUpstreams := make(map[string]struct{})
	for _, nu := range c.ResolvedUpstreams() {
		knownUpstreams[nu.ID] = struct{}{}
	}

	for id, mc := range c.Models {
		if strings.TrimSpace(id) == "" {
			return errors.New("models map must not contain an empty model id")
		}

		mc.Upstream = strings.ToLower(strings.TrimSpace(mc.Upstream))
		if mc.Upstream != "" {
			if _, ok := knownUpstreams[mc.Upstream]; !ok {
				return fmt.Errorf("models.%s.upstream %q does not match any configured upstream", id, mc.Upstream)
			}
		}

		if err := validateOptionalHTTPURL(fmt.Sprintf("models.%s.url", id), mc.URL); err != nil {
			return err
		}

		if err := validateModelMetadata(id, &mc); err != nil {
			return err
		}

		c.Models[id] = mc
	}

	return nil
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

// NamedUpstream pairs a stable upstream ID with its resolved configuration.
type NamedUpstream struct {
	ID     string
	Config UpstreamConfig
}

// ResolvedUpstreams returns all configured upstreams in deterministic order: the primary
// upstream (ID "default") first when upstream.url is set, followed by sorted upstreams map entries.
func (c Config) ResolvedUpstreams() []NamedUpstream {
	var out []NamedUpstream

	if strings.TrimSpace(c.Upstream.URL) != "" {
		primary := c.Upstream
		if primary.Name == "" {
			primary.Name = "default"
		}
		primary.Group = normalizeGroupID(primary.Group)

		out = append(out, NamedUpstream{ID: "default", Config: primary})
	}

	if len(c.Upstreams) == 0 {
		return out
	}

	keys := make([]string, 0, len(c.Upstreams))
	for k := range c.Upstreams {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	for _, id := range keys {
		nc := c.Upstreams[id]
		uc := UpstreamConfig{
			Name:               nc.Name,
			Type:               nc.Type,
			URL:                nc.URL,
			APIKey:             nc.APIKey,
			Group:              normalizeGroupID(nc.Group),
			DefaultModelKind:   nc.DefaultModelKind,
			InjectStreamUsage:  c.Upstream.InjectStreamUsage,
			HeaderTimeout:      nc.HeaderTimeout,
			StreamWriteTimeout: nc.StreamWriteTimeout,
			RetryOnStatus:      nc.RetryOnStatus,
			MaxBodyBytes:       c.Upstream.MaxBodyBytes,
			StripModelPrefixes: c.Upstream.StripModelPrefixes,
		}
		if nc.InjectStreamUsage != nil {
			uc.InjectStreamUsage = *nc.InjectStreamUsage
		}

		if uc.Name == "" {
			uc.Name = id
		}

		if uc.HeaderTimeout <= 0 {
			uc.HeaderTimeout = c.Upstream.HeaderTimeout
		}

		if uc.StreamWriteTimeout <= 0 {
			uc.StreamWriteTimeout = c.Upstream.StreamWriteTimeout
		}

		if uc.RetryOnStatus == nil {
			uc.RetryOnStatus = c.Upstream.RetryOnStatus
		}

		out = append(out, NamedUpstream{ID: id, Config: uc})
	}

	return out
}

func validateNamedUpstream(prefix string, uc *UpstreamConfig, requireURL bool) error {
	uc.Name = strings.TrimSpace(uc.Name)
	uc.Type = strings.ToLower(strings.TrimSpace(uc.Type))
	uc.URL = strings.TrimSpace(uc.URL)

	if uc.Type != "" && !isValidUpstreamType(uc.Type) {
		return fmt.Errorf(
			"%s.type %q must be one of omlx, ollama, vllm, llamacpp, lmstudio, sglang, generic",
			prefix,
			uc.Type,
		)
	}

	if strings.TrimSpace(uc.DefaultModelKind) != "" {
		norm := NormalizeModelKind(uc.DefaultModelKind)
		if norm == "" {
			return fmt.Errorf(
				"%s.default_model_kind %q must be one of chat, embedding, image, audio, rerank, decision",
				prefix,
				uc.DefaultModelKind,
			)
		}

		uc.DefaultModelKind = norm
	} else {
		uc.DefaultModelKind = ""
	}

	if uc.URL == "" {
		if requireURL {
			return fmt.Errorf("%s.url is required", prefix)
		}

		return nil
	}

	parsed, err := url.Parse(uc.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return fmt.Errorf("%s.url %q must be a valid http or https URL", prefix, RedactURL(uc.URL))
	}

	return nil
}

func validateRetryStatuses(field string, statuses []int) error {
	for _, status := range statuses {
		if status < 400 || status > 599 {
			return fmt.Errorf("%s contains invalid HTTP status %d", field, status)
		}
	}

	return nil
}

func (c Config) validateUpstream() error {
	if strings.TrimSpace(c.Upstream.URL) == "" && len(c.Upstreams) == 0 {
		return errors.New("upstream.url or upstreams is required")
	}

	if err := validateNamedUpstream("upstream", &c.Upstream, false); err != nil {
		return err
	}

	if c.Upstream.HeaderTimeout <= 0 {
		return errors.New("upstream.header_timeout must be positive")
	}

	if c.Upstream.StreamWriteTimeout <= 0 {
		return errors.New("upstream.stream_write_timeout must be positive")
	}

	if err := validateRetryStatuses("upstream.retry_on_status", c.Upstream.RetryOnStatus); err != nil {
		return err
	}

	hasPrimary := strings.TrimSpace(c.Upstream.URL) != ""
	for id, nc := range c.Upstreams {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("upstreams.%s: id must match %s", id, idPattern.String())
		}

		if hasPrimary && id == "default" {
			return errors.New("upstreams.default conflicts with primary upstream")
		}

		tmp := UpstreamConfig{
			Name:             nc.Name,
			Type:             nc.Type,
			URL:              nc.URL,
			DefaultModelKind: nc.DefaultModelKind,
		}
		if err := validateNamedUpstream("upstreams."+id, &tmp, true); err != nil {
			return err
		}
		nc.Name = tmp.Name
		nc.Type = tmp.Type
		nc.URL = tmp.URL
		nc.DefaultModelKind = tmp.DefaultModelKind

		if nc.HeaderTimeout < 0 {
			return fmt.Errorf("upstreams.%s.header_timeout must not be negative", id)
		}

		if nc.StreamWriteTimeout < 0 {
			return fmt.Errorf("upstreams.%s.stream_write_timeout must not be negative", id)
		}

		if err := validateRetryStatuses("upstreams."+id+".retry_on_status", nc.RetryOnStatus); err != nil {
			return err
		}

		c.Upstreams[id] = nc
	}

	if c.Upstream.MaxBodyBytes <= 0 {
		return errors.New("upstream.max_body_bytes must be positive")
	}

	if c.Upstream.MaxConcurrentRequests < 0 {
		return errors.New("upstream.max_concurrent_requests must not be negative")
	}

	if c.Upstream.QueueTimeout < 0 {
		return errors.New("upstream.queue_timeout must not be negative")
	}

	if err := c.validateGroups(); err != nil {
		return err
	}

	return nil
}

func validateGroupEntry(id string, gc GroupConfig) (GroupConfig, error) {
	if !idPattern.MatchString(id) {
		return gc, fmt.Errorf("groups.%s: id must match %s", id, idPattern.String())
	}
	gc.Name = strings.TrimSpace(gc.Name)
	if gc.MaxConcurrentRequests != nil && *gc.MaxConcurrentRequests < 0 {
		return gc, fmt.Errorf("groups.%s.max_concurrent_requests must not be negative", id)
	}
	if gc.QueueTimeout != nil && *gc.QueueTimeout < 0 {
		return gc, fmt.Errorf("groups.%s.queue_timeout must not be negative", id)
	}
	if gc.TurnDuration != nil && *gc.TurnDuration <= 0 {
		return gc, fmt.Errorf("groups.%s.turn_duration must be positive", id)
	}

	return gc, nil
}

func (c Config) validateGroups() error {
	for id, gc := range c.Groups {
		validated, err := validateGroupEntry(id, gc)
		if err != nil {
			return err
		}
		c.Groups[id] = validated
	}

	referenced := make(map[string]bool)
	checkRef := func(prefix, raw string) error {
		g := strings.ToLower(strings.TrimSpace(raw))
		if g == "" {
			referenced["default"] = true
			return nil
		}
		if !idPattern.MatchString(g) {
			return fmt.Errorf("%s.group %q must match %s", prefix, raw, idPattern.String())
		}
		if g != "default" {
			if _, ok := c.Groups[g]; !ok {
				return fmt.Errorf("%s.group %q is not declared in groups", prefix, g)
			}
		}
		referenced[g] = true
		return nil
	}

	if strings.TrimSpace(c.Upstream.URL) != "" {
		if err := checkRef("upstream", c.Upstream.Group); err != nil {
			return err
		}
	}
	for id, nc := range c.Upstreams {
		if err := checkRef("upstreams."+id, nc.Group); err != nil {
			return err
		}
	}
	for id := range c.Groups {
		if !referenced[id] {
			return fmt.Errorf("groups.%s is not referenced by any upstream", id)
		}
	}

	return nil
}

func (c Config) validatePolicy() error {
	if c.Policy.DefaultMemberAccess != MemberAccessAllow && c.Policy.DefaultMemberAccess != MemberAccessDeny {
		return fmt.Errorf("policy.default_member_access must be %q or %q", MemberAccessAllow, MemberAccessDeny)
	}

	for id, b := range c.Policy.Budgets {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("policy.budgets.%s: id must match %s", id, idPattern.String())
		}

		if b.Window < time.Minute || b.Window%time.Minute != 0 {
			return fmt.Errorf("policy.budgets.%s.window must be a whole number of minutes (at least 1m)", id)
		}

		if b.MaxActiveTime <= 0 {
			return fmt.Errorf("policy.budgets.%s.max_active_time must be positive", id)
		}
	}

	path := strings.TrimSpace(c.Storage.Path)
	maxWindow := c.Policy.MaxBudgetWindow()
	if maxWindow > 0 && path != "" && path != ":memory:" && c.Storage.Retention > 0 && c.Storage.Retention < maxWindow {
		return fmt.Errorf(
			"storage.retention (%s) must be at least the longest policy.budgets window (%s) when using disk storage",
			c.Storage.Retention,
			maxWindow,
		)
	}

	if c.Policy.MaxUserAPIKeys < 0 {
		return errors.New("policy.max_user_api_keys must not be negative")
	}

	switch strings.ToLower(strings.TrimSpace(c.MCP.Mode)) {
	case "", MCPModeDisabled, MCPModeReadOnly, MCPModeReadWrite:
	default:
		return fmt.Errorf(
			"mcp.mode must be %q, %q, or %q (got %q)",
			MCPModeDisabled,
			MCPModeReadOnly,
			MCPModeReadWrite,
			c.MCP.Mode,
		)
	}

	if c.Policy.ActivityBufferSize < 0 || c.Policy.ActivityBufferSize > maxActivityBufferSize {
		return fmt.Errorf("policy.activity_buffer_size must be between 0 and %d", maxActivityBufferSize)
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
	if len(c.Users) == 0 {
		return errors.New("at least one user must be configured")
	}

	seenNames := make(map[string]string, len(c.Users))

	for id, u := range c.Users {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("user id %q must match %s", id, idPattern.String())
		}

		name := strings.TrimSpace(u.Name)
		if name == "" {
			return fmt.Errorf("user %q must have a non-empty name", id)
		}

		if prev, exists := seenNames[name]; exists {
			return fmt.Errorf("user name %q is duplicated by %q and %q", name, prev, id)
		}

		seenNames[name] = id

		if u.Role != RoleAdmin && u.Role != RoleMember {
			return fmt.Errorf("user %q has invalid role %q (must be %q or %q)", id, u.Role, RoleAdmin, RoleMember)
		}
	}

	return nil
}

func (c Config) validateClients() error {
	if len(c.Clients) == 0 {
		return errors.New("at least one client must be configured")
	}

	seenKeys := make(map[string]string, len(c.Clients))
	seenIdentities := make(map[string]string, len(c.Clients))
	trustedEnabled := strings.TrimSpace(c.TrustedProxyListen) != ""

	for id, cl := range c.Clients {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("client id %q must match %s", id, idPattern.String())
		}

		if _, ok := c.Users[cl.User]; !ok {
			return fmt.Errorf("client %q references unknown user %q", id, cl.User)
		}

		trimmedKey := strings.TrimSpace(cl.Key)
		trimmedIdent := strings.TrimSpace(cl.Identity)

		if trimmedKey == "" && trimmedIdent == "" {
			return fmt.Errorf("client %q must configure at least one of key or identity", id)
		}

		if trimmedKey == "" && !trustedEnabled {
			return fmt.Errorf("client %q has no key and requires trusted_proxy_listen to be configured", id)
		}

		if trimmedKey != "" {
			if prev, exists := seenKeys[trimmedKey]; exists {
				return fmt.Errorf("client %q shares a duplicate key with %q", id, prev)
			}

			seenKeys[trimmedKey] = id
		}

		if trimmedIdent != "" {
			normIdent := strings.ToLower(trimmedIdent)
			if prev, exists := seenIdentities[normIdent]; exists {
				return fmt.Errorf("client %q shares a duplicate identity with %q", id, prev)
			}

			seenIdentities[normIdent] = id
		}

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

func isValidUpstreamType(t string) bool {
	switch t {
	case "omlx", "ollama", "vllm", "llamacpp", "lmstudio", "sglang", "generic":
		return true
	default:
		return false
	}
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
