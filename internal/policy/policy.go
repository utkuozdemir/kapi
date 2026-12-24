package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/utkuozdemir/kapi/internal/config"
)

// AccessState is the fixed-label enum exported by kapi_user_access_state{user}.
// The values are a public metric contract, so gaps are never reused.
type AccessState int

const (
	AccessAllowed            AccessState = 0
	AccessDeniedBlocked      AccessState = 5
	AccessDeniedBlockedIndef AccessState = 6
	AccessLow                AccessState = 7
	AccessHigh               AccessState = 8
	AccessTop                AccessState = 9
	AccessExclusive          AccessState = 10
	AccessDeniedExclusive    AccessState = 11
)

const (
	minRetryAfterSecs = 3
	maxRetryAfterSecs = 15
)

// UserPause holds a User's pause state (timed or indefinite when Until is nil).
type UserPause struct {
	Until  *time.Time `yaml:"until,omitempty"`
	Preset string     `yaml:"preset,omitempty"`
	Reason string     `yaml:"reason,omitempty"`
}

// ModelAccess is the explicit per-user override state for one Model.
type ModelAccess string

const (
	ModelAccessInherit ModelAccess = "inherit"
	ModelAccessAllow   ModelAccess = "allow"
	ModelAccessDeny    ModelAccess = "deny"
)

// UserModelAccessRule overrides global member model access for one (User, Model) pair.
type UserModelAccessRule struct {
	User   string      `yaml:"user"`
	Model  string      `yaml:"model"`
	Access ModelAccess `yaml:"access"`
}

// GroupCapacityOverride stores persisted runtime concurrency and queue overrides for one group.
// Without a QueueTimeout the configured one applies, and "0s" turns the queue off.
type GroupCapacityOverride struct {
	MaxConcurrentRequests int    `yaml:"max_concurrent_requests"`
	QueueTimeout          string `yaml:"queue_timeout,omitempty"`
}

// PersistedState is atomically written to state.yaml.
type PersistedState struct {
	Maintenance            bool                                  `yaml:"maintenance,omitempty"`
	MaintenanceReason      string                                `yaml:"maintenance_reason,omitempty"`
	GroupCapacityOverrides map[string]GroupCapacityOverride      `yaml:"group_capacity_overrides,omitempty"`
	UserPauses             map[string]*UserPause                 `yaml:"user_pauses,omitempty"`
	ModelMemberEnabled     map[string]bool                       `yaml:"model_member_enabled,omitempty"`
	ModelMemberChangedAt   map[string]time.Time                  `yaml:"model_member_changed_at,omitempty"`
	UserModelAccess        []UserModelAccessRule                 `yaml:"user_model_access,omitempty"`
	AccessLevels           map[string]map[string]UserAccessLevel `yaml:"access_levels,omitempty"`
	BudgetResetAt          map[string]time.Time                  `yaml:"budget_reset_at,omitempty"`
	BudgetEnforced         map[string]map[string]bool            `yaml:"budget_enforced,omitempty"` // by user and budget
	RuntimeUsers           map[string]RuntimeUser                `yaml:"runtime_users,omitempty"`
	RuntimeClients         map[string]RuntimeClient              `yaml:"runtime_clients,omitempty"`
}

type activeReq struct {
	id                uint64
	userID            string
	userName          string
	clientID          string
	metricsClientID   string
	model             string
	groupID           string
	upstreamID        string
	memory            modelRef
	startedAt         time.Time
	cancel            context.CancelFunc
	exemptConcurrency bool
	runAlone          bool // nothing else can start in the group while this request runs
	firstTokenUnixNs  atomic.Int64
	streamedTokens    atomic.Int64
}

// AdmitOptions controls per-request admission behavior.
type AdmitOptions struct {
	ExemptConcurrency bool
	Group             string
	Upstream          string
	BodyBytes         int
}

// ActiveKey identifies a (user, client, model) tuple for active metrics.
type ActiveKey struct {
	User   string
	Client string
	Model  string
}

// Decision describes why an inference request was allowed or denied.
type Decision struct {
	Allowed              bool
	HTTPStatus           int
	Reason               string
	Message              string
	AdminMessage         string // Optional internal/admin detail (e.g. the name of the user with exclusive access). Never sent to denied clients.
	AvailableAt          int64  // 0 = now, -1 = indefinite, >0 = unix seconds
	RetryAfterSeconds    int    // >0 only for short retryable denials (always <= 60)
	NoRetry              bool   // true sets x-should-retry: false
	ConcurrencyLimit     int    // >0 when upstream concurrency cap applies to this request
	ConcurrencyAvailable int
}

// Lease tracks an admitted in-flight request. Call Release when upstream work finishes.
type Lease struct {
	engine    *Engine
	req       *activeReq
	startedAt time.Time
	waiter    *queueWaiter
	released  bool
	mu        sync.Mutex
}

// QueueWait returns the total time the request spent in the queue before admission, summed over segments when a
// rejected attempt goes back into the queue. It is zero when the request started without waiting.
func (l *Lease) QueueWait() time.Duration {
	if l == nil || l.waiter == nil || !l.waiter.waited {
		return 0
	}

	wait := l.waiter.waitTotal
	if seg := l.startedAt.Sub(l.waiter.waitStart); seg > 0 {
		wait += seg
	}

	return wait
}

// QueueWaitReason reports why the request waited, as recorded by the scheduler. It is empty when it did not wait.
func (l *Lease) QueueWaitReason() WaitReason {
	if l == nil || l.waiter == nil || !l.waiter.waited {
		return ""
	}

	return l.waiter.reason
}

// GroupID returns the group the lease was admitted in.
func (l *Lease) GroupID() string {
	if l == nil || l.req == nil {
		return ""
	}

	return l.req.groupID
}

// StartedAt returns when the request was admitted under the policy lock.
func (l *Lease) StartedAt() time.Time {
	if l == nil {
		return time.Time{}
	}

	return l.startedAt
}

// UpdateStreamProgress records lock-free streaming progress for live UI indicators.
func (l *Lease) UpdateStreamProgress(firstTokenAt time.Time, streamedTokens int64) {
	if l == nil || l.req == nil {
		return
	}
	if !firstTokenAt.IsZero() && l.req.firstTokenUnixNs.Load() == 0 {
		l.req.firstTokenUnixNs.CompareAndSwap(0, firstTokenAt.UTC().UnixNano())
	}
	if streamedTokens > 0 {
		l.req.streamedTokens.Store(streamedTokens)
	}
}

// Release marks the request as finished, records its active time, and starts waiting requests.
func (l *Lease) Release() { l.release(true) }

// ReleaseUnserved is Release for a request which the upstream never got.
func (l *Lease) ReleaseUnserved() { l.release(false) }

func (l *Lease) release(served bool) {
	if !l.markReleased() {
		return
	}

	l.engine.mu.Lock()
	defer l.engine.mu.Unlock()

	now := l.engine.now()
	l.engine.finishLocked(l.req, now, served)
	l.engine.dispatchLocked(l.req.groupID, now)
}

func (l *Lease) markReleased() bool {
	if l == nil {
		return false
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if l.released {
		return false
	}
	l.released = true

	return true
}

// ActiveRequestSnapshot describes one in-flight request for the admin UI.
type ActiveRequestSnapshot struct {
	ID             uint64
	UserID         string
	UserName       string
	ClientID       string
	Model          string
	Group          string
	Upstream       string
	StartedAt      time.Time
	FirstTokenAt   time.Time
	StreamedTokens int64
}

// ClientSummary describes one configured or runtime-created client belonging to a User.
type ClientSummary struct {
	ID  string
	Key *ClientKeySummary
}

// UpstreamHealth summarizes the latest upstream /v1/models check.
type UpstreamHealth struct {
	Healthy    bool
	LastCheck  time.Time
	LastError  string
	ModelCount int
}

// NamedUpstreamHealth pairs an upstream's identity with its latest health check.
type NamedUpstreamHealth struct {
	UpstreamHealth

	ID   string
	Name string
	Type string
	URL  string
}

// UserSnapshot is the evaluated state of one User at snapshot time.
type UserSnapshot struct {
	ID              string
	Name            string
	Role            config.Role
	AccessState     AccessState
	AvailableAt     int64 // 0 = now, -1 = indefinite, >0 = unix seconds
	PausePreset     string
	PauseUntil      *time.Time
	PauseReason     string
	Provisioned     bool
	ActiveModels    []string
	Clients         []ClientSummary
	LastActive      time.Time
	SessionRequests int64
	SessionTokens   int64
	Budgets         []BudgetStatus
}

// ModelInfo holds optional display metadata for a model returned by GET /v1/kapi/status.
type ModelInfo struct {
	URL    string              `json:"url,omitempty"`
	Tags   []string            `json:"tags,omitempty"`
	Scores *config.ModelScores `json:"scores,omitempty"`
}

// UserGroupStatus summarizes one contention group in GET /v1/kapi/status.
type UserGroupStatus struct {
	ID                    string  `json:"id"`
	Name                  string  `json:"name"`
	Status                string  `json:"status"`
	Available             bool    `json:"available"`
	Holder                string  `json:"holder,omitempty"`
	Reason                string  `json:"reason,omitempty"`
	AvailableAt           *string `json:"available_at,omitempty"`
	Indefinite            bool    `json:"indefinite,omitempty"`
	MaxConcurrentRequests int     `json:"max_concurrent_requests,omitempty"`
	ActiveRequests        *int    `json:"active_requests,omitempty"`
}

// UserStatus is the self-serve availability view returned by GET /v1/kapi/status.
type UserStatus struct {
	User                  string               `json:"user"`
	Client                string               `json:"client"`
	Role                  string               `json:"role"`
	Status                string               `json:"status"`
	Available             bool                 `json:"available"`
	Holder                string               `json:"holder,omitempty"`
	Reason                string               `json:"reason,omitempty"`
	AvailableAt           *string              `json:"available_at,omitempty"`
	Indefinite            bool                 `json:"indefinite,omitempty"`
	Models                []string             `json:"models"`
	ModelInfo             map[string]ModelInfo `json:"model_info,omitempty"`
	MaxConcurrentRequests int                  `json:"max_concurrent_requests,omitempty"`
	ActiveRequests        *int                 `json:"active_requests,omitempty"`
	Budgets               []BudgetStatus       `json:"budgets,omitempty"`
	Groups                []UserGroupStatus    `json:"groups,omitempty"`
}

// DiscoveredModel describes a model returned by an upstream /v1/models endpoint.
type DiscoveredModel struct {
	ID            string
	Kind          string
	Upstream      string
	ContextWindow int
	ContextFixed  bool // ContextWindow does not depend on whether the model is loaded
	Capabilities  config.ModelCapabilities
	LoadState     ModelLoadState
}

// QueuedRequestSnapshot captures one request waiting in the queue of a group.
type QueuedRequestSnapshot struct {
	ID        uint64
	UserID    string
	UserName  string
	ClientID  string
	Model     string
	Group     string
	Upstream  string
	QueuedAt  time.Time
	TimeoutAt time.Time
	Reason    WaitReason
}

// GroupSnapshot is the point-in-time state of one contention group.
type GroupSnapshot struct {
	ID                    string
	Name                  string
	MaxConcurrentRequests int
	QueueTimeout          time.Duration
	TurnDuration          time.Duration
	CapacityOverridden    bool
	CountedActiveInFlight int
	TotalActiveInFlight   int
	QueuedRequests        int
	AccessLevels          []AccessLevelStatus // users whose access is not normal, the highest level first
}

// Snapshot is a consistent point-in-time view used by both /metrics and the admin UI.
type Snapshot struct {
	Now                   time.Time
	Maintenance           bool
	MaintenanceReason     string
	AccessLevels          []AccessLevelStatus // of the first group
	Groups                []GroupSnapshot
	GroupUserAccess       map[string]map[string]AccessState
	Users                 []UserSnapshot
	DiscoveredModels      []string
	StaleModels           []string
	ModelMemberEnabled    map[string]bool
	ModelMemberChangedAt  map[string]time.Time
	ModelKinds            map[string]string
	ModelContextWindows   map[string]int
	ModelFixedContexts    map[string]int // only those which do not depend on whether the model is loaded
	ModelCapabilities     map[string]config.ModelCapabilities
	ModelUpstreams        map[string]string
	ModelUpstreamLists    map[string][]string
	UserModelAccess       []UserModelAccessRule
	ModelLastUsed         map[string]time.Time
	ActiveRequests        map[ActiveKey]int
	ActiveRequestList     []ActiveRequestSnapshot
	QueuedRequests        []QueuedRequestSnapshot
	ActiveSecondsTotal    map[ActiveKey]float64
	TotalActiveInFlight   int
	CountedActiveInFlight int
	MaxConcurrentRequests int
	LiveStreamingRequests int
	LiveStreamedTokens    int64
	Upstream              UpstreamHealth
	Upstreams             []NamedUpstreamHealth
	UpstreamRuntime       map[string]UpstreamRuntime
	ModelRuntime          map[string]ModelRuntime
	UpstreamModelRuntime  map[string]map[string]ModelRuntime
}

// Engine enforces all kapi access policies, persists runtime state, and tracks in-flight requests.
type Engine struct {
	mu        sync.Mutex
	cfg       config.Config
	stateFile string
	now       func() time.Time

	groups               []config.NamedGroup
	groupMap             map[string]config.NamedGroup
	upstreamGroups       map[string]string
	state                PersistedState
	lastRequestAt        map[groupUserKey]time.Time // when a user last had a request
	turns                map[string]*groupTurns
	modelSizes           map[modelRef]int64
	memoryLimits         map[string]int64
	discoveredModels     []string
	modelKinds           map[string]string
	modelContextWindows  map[string]int
	modelFixedContexts   map[string]int
	modelCapabilities    map[string]config.ModelCapabilities
	modelUpstreams       map[string]string
	modelUpstreamLists   map[string][]string
	upstreamDefaultKinds map[string]string
	nextReqID            uint64
	active               map[uint64]*activeReq
	completedSeconds     map[ActiveKey]float64
	waiters              map[string][]*queueWaiter
	queuedBodyBytes      int64
	groupEWMA            map[string]*ewmaDuration

	userLastActive      map[string]time.Time
	userSessionReqs     map[string]int64
	userSessionToks     map[string]int64
	modelLastUsed       map[string]time.Time
	upstream            UpstreamHealth
	upstreamHealth      map[string]NamedUpstreamHealth
	upstreamRuntime     map[string]UpstreamRuntime
	budgetDefs          []budgetDef
	budgetBuckets       map[string][]budgetBucket
	startupWarnings     []string
	staticUsers         map[string]bool
	provisionedUsers    map[string]bool
	suppressedClientIDs map[string]bool
	runtimeKeyIndex     atomic.Pointer[map[[32]byte]RuntimeKeyIdentity]
}

// New creates a policy Engine from cfg, loading existing stateFile if present.
func New(cfg config.Config, stateFile string, now func() time.Time) (*Engine, error) {
	if now == nil {
		now = time.Now
	}

	if cfg.Users != nil {
		cfg.Users = maps.Clone(cfg.Users)
	} else {
		cfg.Users = make(map[string]config.UserConfig)
	}
	if cfg.Clients != nil {
		cfg.Clients = maps.Clone(cfg.Clients)
	} else {
		cfg.Clients = make(map[string]config.ClientConfig)
	}

	groups := cfg.ResolvedGroups()
	groupMap := make(map[string]config.NamedGroup, len(groups))
	for _, g := range groups {
		groupMap[g.ID] = g
	}
	upstreamGroups := make(map[string]string)
	upstreamDefaultKinds := make(map[string]string)
	for _, nu := range cfg.ResolvedUpstreams() {
		upstreamGroups[nu.ID] = nu.Config.Group
		if k := config.NormalizeModelKind(nu.Config.DefaultModelKind); k != "" {
			upstreamDefaultKinds[nu.ID] = k
		}
	}

	e := &Engine{
		cfg:                  cfg,
		stateFile:            stateFile,
		now:                  now,
		groups:               groups,
		groupMap:             groupMap,
		upstreamGroups:       upstreamGroups,
		lastRequestAt:        make(map[groupUserKey]time.Time),
		turns:                make(map[string]*groupTurns),
		modelSizes:           make(map[modelRef]int64),
		memoryLimits:         make(map[string]int64),
		active:               make(map[uint64]*activeReq),
		completedSeconds:     make(map[ActiveKey]float64),
		waiters:              make(map[string][]*queueWaiter),
		groupEWMA:            make(map[string]*ewmaDuration),
		userLastActive:       make(map[string]time.Time),
		userSessionReqs:      make(map[string]int64),
		userSessionToks:      make(map[string]int64),
		modelLastUsed:        make(map[string]time.Time),
		modelKinds:           make(map[string]string),
		modelContextWindows:  make(map[string]int),
		modelUpstreams:       make(map[string]string),
		modelUpstreamLists:   make(map[string][]string),
		upstreamDefaultKinds: upstreamDefaultKinds,
		upstreamHealth:       make(map[string]NamedUpstreamHealth),
		upstreamRuntime:      make(map[string]UpstreamRuntime),
		budgetDefs:           buildBudgetDefs(cfg),
		budgetBuckets:        make(map[string][]budgetBucket),
		state: PersistedState{
			UserPauses:           make(map[string]*UserPause),
			ModelMemberEnabled:   make(map[string]bool),
			ModelMemberChangedAt: make(map[string]time.Time),
			BudgetResetAt:        make(map[string]time.Time),
		},
	}

	if stateFile != "" {
		if err := e.loadState(); err != nil {
			return nil, err
		}
	}

	userWarnings := e.reconcileRuntimeUsers()
	groupWarnings := e.ensureDefaults()
	clientWarnings := e.reconcileRuntimeClients()
	levelWarnings := e.reconcileAccessLevels()
	e.startupWarnings = slices.Concat(userWarnings, groupWarnings, clientWarnings, levelWarnings)

	return e, nil
}

func (e *Engine) isMultiGroup() bool {
	return len(e.groups) > 1
}

func (e *Engine) soleGroupID() string {
	if len(e.groups) > 0 {
		return e.groups[0].ID
	}

	return "default"
}

func (e *Engine) resolveGroupIDLocked(raw string) (string, error) {
	gid := strings.ToLower(strings.TrimSpace(raw))
	if gid == "" {
		if e.isMultiGroup() {
			return "", ErrGroupRequired
		}

		return e.soleGroupID(), nil
	}
	if len(e.groupMap) == 0 && gid == "default" {
		return gid, nil
	}
	if _, ok := e.groupMap[gid]; !ok {
		return "", fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	return gid, nil
}

func (e *Engine) groupNameLocked(gid string) string {
	if g, ok := e.groupMap[gid]; ok && g.Name != "" {
		return g.Name
	}

	return gid
}

func (e *Engine) groupTargetLabelLocked(gid string) string {
	if !e.isMultiGroup() {
		return "Server"
	}

	return "Group " + e.groupNameLocked(gid)
}

func (e *Engine) ensureDefaults() []string {
	if e.state.UserPauses == nil {
		e.state.UserPauses = make(map[string]*UserPause)
	}

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.ModelMemberChangedAt == nil {
		e.state.ModelMemberChangedAt = make(map[string]time.Time)
	}

	warnings := e.validateGroupCapacityOverridesLocked()

	e.state.UserModelAccess = normalizeUserModelAccess(e.state.UserModelAccess)

	return warnings
}

type userModelKey struct {
	user  string
	model string
}

func normalizeUserModelAccess(rules []UserModelAccessRule) []UserModelAccessRule {
	if len(rules) == 0 {
		return nil
	}

	dedup := make(map[userModelKey]ModelAccess, len(rules))
	for _, r := range rules {
		user := strings.TrimSpace(r.User)
		model := r.Model
		if user == "" || model == "" {
			continue
		}

		if r.Access != ModelAccessAllow && r.Access != ModelAccessDeny {
			continue
		}

		dedup[userModelKey{user: user, model: model}] = r.Access
	}

	if len(dedup) == 0 {
		return nil
	}

	out := make([]UserModelAccessRule, 0, len(dedup))
	for k, access := range dedup {
		out = append(out, UserModelAccessRule{User: k.user, Model: k.model, Access: access})
	}

	slices.SortFunc(out, func(a, b UserModelAccessRule) int {
		if cmp := strings.Compare(a.User, b.User); cmp != 0 {
			return cmp
		}

		return strings.Compare(a.Model, b.Model)
	})

	return out
}

func (e *Engine) isModelAllowedForUserLocked(userID, model string) bool {
	u, ok := e.cfg.Users[userID]
	if !ok {
		return false
	}

	if u.Role == config.RoleAdmin {
		return true
	}

	for _, rule := range e.state.UserModelAccess {
		if rule.User == userID && rule.Model == model {
			return rule.Access == ModelAccessAllow
		}
	}

	return e.isModelEnabledForMemberLocked(model)
}

// StartupWarnings returns non-fatal warnings about persisted state that has no effect under the current config.
func (e *Engine) StartupWarnings() []string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return slices.Clone(e.startupWarnings)
}

func (e *Engine) loadState() error {
	raw, err := os.ReadFile(e.stateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}

		return fmt.Errorf("read state file: %w", err)
	}

	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}

	var st PersistedState
	if err := yaml.Unmarshal(raw, &st); err != nil {
		return fmt.Errorf("parse state file: %w", err)
	}

	e.state = st

	return nil
}

func (e *Engine) saveStateLocked() error {
	if e.stateFile == "" {
		return nil
	}

	data, err := yaml.Marshal(&e.state)
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}

	dir := filepath.Dir(e.stateFile)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("mkdir state dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".kapi-state-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp state: %w", err)
	}

	tmpName := tmp.Name()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)

		return fmt.Errorf("write temp state: %w", err)
	}

	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)

		return fmt.Errorf("close temp state: %w", err)
	}

	if err := os.Rename(tmpName, e.stateFile); err != nil {
		_ = os.Remove(tmpName)

		return fmt.Errorf("rename temp state: %w", err)
	}

	return nil
}

func (e *Engine) expireLocked(now time.Time) {
	e.expireAccessLevelsLocked(now)

	for id, p := range e.state.UserPauses {
		if p != nil && p.Until != nil && !now.Before(*p.Until) {
			delete(e.state.UserPauses, id)
		}
	}

	e.pruneBudgetResetsLocked(now)
}

func (e *Engine) isModelEnabledForMemberLocked(model string) bool {
	if enabled, ok := e.state.ModelMemberEnabled[model]; ok {
		return enabled
	}

	return e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
}

func (e *Engine) isUserBlockedLocked(userID string, now time.Time) (bool, *time.Time) {
	p := e.state.UserPauses[userID]
	if p == nil {
		return false, nil
	}

	if p.Until == nil {
		return true, nil
	}

	if now.Before(*p.Until) {
		return true, p.Until
	}

	return false, nil
}

func (e *Engine) totalActiveInGroupLocked(groupID string) int {
	n := 0
	for _, req := range e.active {
		if groupID == "" || req.groupID == groupID {
			n++
		}
	}

	return n
}

func (e *Engine) countedActiveInGroupLocked(groupID string) int {
	n := 0
	for _, req := range e.active {
		if !req.exemptConcurrency && (groupID == "" || req.groupID == groupID) {
			n++
		}
	}

	return n
}

func (e *Engine) validateGroupCapacityOverridesLocked() []string {
	if e.state.GroupCapacityOverrides == nil {
		e.state.GroupCapacityOverrides = make(map[string]GroupCapacityOverride)

		return nil
	}

	var warnings []string
	for gid, ov := range e.state.GroupCapacityOverrides {
		cfgGroup, ok := e.groupMap[gid]
		if !ok {
			delete(e.state.GroupCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for unknown group %q", gid))

			continue
		}

		parsedTimeout := cfgGroup.QueueTimeout
		if raw := strings.TrimSpace(ov.QueueTimeout); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil {
				delete(e.state.GroupCapacityOverrides, gid)
				warnings = append(
					warnings,
					fmt.Sprintf(
						"ignoring state.yaml capacity override for group %q: invalid queue_timeout %q",
						gid,
						ov.QueueTimeout,
					),
				)

				continue
			}
			parsedTimeout = d
		}

		if err := validateGroupCapacity(ov.MaxConcurrentRequests, parsedTimeout); err != nil {
			delete(e.state.GroupCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for group %q: %v", gid, err))

			continue
		}

		if ov.MaxConcurrentRequests == cfgGroup.MaxConcurrentRequests &&
			parsedTimeout == cfgGroup.QueueTimeout {
			delete(e.state.GroupCapacityOverrides, gid)

			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"state.yaml capacity override is active for group %q (max_concurrent=%d, queue_timeout=%s)",
			gid,
			ov.MaxConcurrentRequests,
			parsedTimeout,
		))
	}

	return warnings
}

func validateGroupCapacity(maxConc int, queueTimeout time.Duration) error {
	if maxConc < 0 {
		return fmt.Errorf("%w: max_concurrent_requests must be >= 0", ErrInvalidCapacity)
	}
	if queueTimeout < 0 {
		return fmt.Errorf("%w: queue_timeout must be >= 0", ErrInvalidCapacity)
	}

	return nil
}

func (e *Engine) effectiveGroupLocked(groupID string) (config.NamedGroup, bool) {
	g, ok := e.groupMap[groupID]
	if !ok {
		return config.NamedGroup{}, false
	}
	if ov, hasOv := e.state.GroupCapacityOverrides[groupID]; hasOv {
		g.MaxConcurrentRequests = ov.MaxConcurrentRequests
		if d, err := time.ParseDuration(strings.TrimSpace(ov.QueueTimeout)); err == nil && d >= 0 {
			g.QueueTimeout = d
		}
	}

	return g, true
}

func (e *Engine) groupMaxConcurrentLocked(groupID string) int {
	if g, ok := e.effectiveGroupLocked(groupID); ok {
		return g.MaxConcurrentRequests
	}

	return e.cfg.Upstream.MaxConcurrentRequests
}

// ModelMetadata is what is known about a model on one upstream. The config goes before what the upstream reports.
type ModelMetadata struct {
	Kind            string // empty when unknown
	ContextWindow   int    // 0 when unknown
	MaxOutputTokens int    // 0 when unknown
	Capabilities    config.ModelCapabilities
}

// ModelMetadata returns the metadata of a discovered model.
func (e *Engine) ModelMetadata(dm DiscoveredModel) ModelMetadata {
	e.mu.Lock()
	defer e.mu.Unlock()

	var polled ModelRuntime
	if rt, ok := e.upstreamRuntime[dm.Upstream]; ok && rt.Error == "" {
		polled = rt.Models[dm.ID]
	}

	mc := e.cfg.Models[dm.ID]
	meta := ModelMetadata{
		Kind: cmp.Or(
			strings.TrimSpace(mc.Kind),
			config.NormalizeModelKind(dm.Kind),
			polled.Kind,
			e.upstreamDefaultKinds[dm.Upstream],
		),
		ContextWindow: cmp.Or(dm.ContextWindow, polled.ContextWindow),
		Capabilities:  mc.Capabilities.MergeDefaults(dm.Capabilities).MergeDefaults(polled.Capabilities),
	}
	if mc.ContextWindow != nil {
		meta.ContextWindow = *mc.ContextWindow
	}
	if mc.MaxOutputTokens != nil {
		meta.MaxOutputTokens = *mc.MaxOutputTokens
	}

	return meta
}

func nextCapacityRetryAfterSecs() int {
	span := maxRetryAfterSecs - minRetryAfterSecs + 1
	return minRetryAfterSecs + rand.IntN(span) //nolint:gosec // Non-cryptographic retry jitter.
}

func (e *Engine) resolveAdmitGroupLocked(model string, opts AdmitOptions) string {
	if groupID := strings.ToLower(strings.TrimSpace(opts.Group)); groupID != "" {
		return groupID
	}
	if opts.Upstream != "" && e.upstreamGroups[opts.Upstream] != "" {
		return e.upstreamGroups[opts.Upstream]
	}
	norm := e.normalizeModelLocked(model)
	if uid := e.modelUpstreams[norm]; uid != "" && e.upstreamGroups[uid] != "" {
		return e.upstreamGroups[uid]
	}

	return e.soleGroupID()
}

// checkPolicyLocked returns the denial of a request which must not start and must not wait either.
func (e *Engine) checkPolicyLocked(groupID string, w *queueWaiter, now time.Time) (Decision, bool) {
	if _, ok := e.cfg.Users[w.userID]; !ok {
		return Decision{
			HTTPStatus: http.StatusUnauthorized,
			Reason:     "unknown_user",
			Message:    "unknown user",
		}, true
	}

	if owner, _, ok := e.clientLocked(w.clientID); !ok || owner != w.userID {
		return Decision{
			HTTPStatus: http.StatusUnauthorized,
			Reason:     "unknown_client",
			Message:    "unknown client",
		}, true
	}

	// Maintenance stops all new requests while the running ones finish.
	if e.state.Maintenance {
		return e.maintenanceDeniedDecisionLocked(), true
	}

	// A request waits for the end of the exclusive access only when that is within its queue timeout.
	if holder, endsAt, excluded := e.exclusiveOfOtherLocked(groupID, w.userID); excluded &&
		(!w.canWait || endsAt.After(w.timeoutAt)) {
		label := e.groupTargetLabelLocked(groupID)
		until := e.state.AccessLevels[groupID][holder].Until.UTC().Format(time.RFC3339)

		return Decision{
			HTTPStatus: http.StatusServiceUnavailable,
			Reason:     "exclusive",
			Message:    fmt.Sprintf("%s is used exclusively by another user until %s at the latest", label, until),
			AdminMessage: fmt.Sprintf(
				"%s is used exclusively by %s until %s at the latest",
				label,
				e.cfg.Users[holder].Name,
				until,
			),
			AvailableAt: e.earliestAvailableInGroupLocked(groupID, w.userID, now),
			NoRetry:     true,
		}, true
	}

	if blocked, until := e.isUserBlockedLocked(w.userID, now); blocked {
		return Decision{
			HTTPStatus:  http.StatusServiceUnavailable,
			Reason:      "paused",
			Message:     formatBlockedDenied(until, e.state.UserPauses[w.userID].Reason),
			AvailableAt: e.earliestAvailableInGroupLocked(groupID, w.userID, now),
		}, true
	}

	// Admins are exempt. Per-user overrides take precedence over the toggle for all members.
	if !e.isModelAllowedForUserLocked(w.userID, w.model) {
		return Decision{
			HTTPStatus: http.StatusForbidden,
			Reason:     "model_disabled",
			Message:    fmt.Sprintf("Model %q is not enabled for your account", w.model),
		}, true
	}

	return e.budgetDenialLocked(w.userID, now)
}

func (e *Engine) startLocked(groupID string, w *queueWaiter, now time.Time) (Decision, *Lease) {
	_, metricsClientID, _ := e.clientLocked(w.clientID)
	req := &activeReq{
		id:                w.id,
		userID:            w.userID,
		clientID:          w.clientID,
		metricsClientID:   metricsClientID,
		model:             e.normalizeModelLocked(w.model),
		memory:            w.memory,
		groupID:           groupID,
		upstreamID:        w.opts.Upstream,
		startedAt:         now,
		userName:          w.userName,
		cancel:            w.cancel,
		exemptConcurrency: w.opts.ExemptConcurrency,
		runAlone:          w.runAlone,
	}
	e.active[w.id] = req

	dec := Decision{Allowed: true}
	if !w.opts.ExemptConcurrency {
		e.groupTurnsLocked(groupID).recordStart(w.userID, now)
		if maxConc := e.groupMaxConcurrentLocked(groupID); maxConc > 0 {
			dec.ConcurrencyLimit = maxConc
			dec.ConcurrencyAvailable = max(maxConc-e.countedActiveInGroupLocked(groupID), 0)
		}
	}

	return dec, &Lease{engine: e, req: req, waiter: w, startedAt: now}
}

func (e *Engine) budgetDenialLocked(userID string, now time.Time) (Decision, bool) {
	blocked, bs, availUnix := e.checkBudgetsLocked(userID, now)
	if !blocked {
		return Decision{}, false
	}

	retryAfter := 0
	msg := bs.Label + " exhausted"
	if availUnix > 0 {
		wait := time.Unix(availUnix, 0).Sub(now)
		if wait > 0 && wait <= 60*time.Second {
			retryAfter = min(max(int(math.Ceil(wait.Seconds())), 1), 60)
		}
		msg = fmt.Sprintf("%s exhausted, available again in %s", bs.Label, formatBudgetWait(availUnix, now))
	}

	return Decision{
		HTTPStatus:        http.StatusTooManyRequests,
		Reason:            "budget_exceeded",
		Message:           msg,
		AvailableAt:       availUnix,
		RetryAfterSeconds: retryAfter,
		NoRetry:           true,
	}, true
}

// finishLocked removes a running request. A request which the upstream rejected (served is false) says nothing
// about how long requests take, does not count for the budgets, and does not keep its model in memory.
func (e *Engine) finishLocked(req *activeReq, now time.Time, served bool) {
	delete(e.active, req.id)

	elapsed := now.Sub(req.startedAt)
	if elapsed > 0 {
		key := ActiveKey{User: req.userID, Client: req.metricsClientID, Model: req.model}
		e.completedSeconds[key] += elapsed.Seconds()
		if served {
			e.recordBudgetUsageLocked(req.userID, now, elapsed)
		}
	}
	e.lastRequestAt[groupUserKey{group: req.groupID, user: req.userID}] = now

	if !served {
		return
	}
	t := e.groupTurnsLocked(req.groupID)
	t.recentModels[userModel{user: req.userID, model: req.memory}] = now
	if !req.exemptConcurrency {
		t.recentSlots[req.userID] = now
		e.recordGroupDurationLocked(req.groupID, elapsed.Seconds())
	}
}

// normalizeModelLocked maps unrecognized model IDs to "unknown" to bound Prometheus cardinality.
func (e *Engine) normalizeModelLocked(model string) string {
	if model == "" {
		return "unknown"
	}

	if slices.Contains(e.discoveredModels, model) {
		return model
	}

	if _, ok := e.state.ModelMemberEnabled[model]; ok {
		return model
	}

	return "unknown"
}

// NormalizeModel returns the canonical model label (or "unknown" if unrecognized).
func (e *Engine) NormalizeModel(model string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.normalizeModelLocked(model)
}

// ValidateGroup returns nil if groupID is empty or matches a configured contention group,
// and ErrGroupNotFound otherwise.
func (e *Engine) ValidateGroup(groupID string) error {
	gid := strings.ToLower(strings.TrimSpace(groupID))
	if gid == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.groupMap) == 0 && gid == "default" {
		return nil
	}
	if _, ok := e.groupMap[gid]; !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	return nil
}

// AbortRequests cancels running requests in all groups and returns how many were canceled.
func (e *Engine) AbortRequests() int {
	return e.AbortRequestsInGroup("")
}

// AbortRequestsInGroup cancels the running requests in groupID (or in all groups when groupID is empty) and
// returns how many were canceled. Waiting requests stay in the queue. Except during maintenance, the requests of
// users above normal access keep running, or only those of the User with exclusive access if there is one.
func (e *Engine) AbortRequestsInGroup(groupID string) int {
	e.mu.Lock()
	e.expireLocked(e.now())
	gid := strings.ToLower(strings.TrimSpace(groupID))

	cancels := make([]context.CancelFunc, 0, len(e.active))
	for _, req := range e.active {
		if (gid != "" && req.groupID != gid) || req.cancel == nil {
			continue
		}
		if !e.state.Maintenance && e.userLevelLocked(req.groupID, req.userID).aboveNormal() {
			if _, _, excluded := e.exclusiveOfOtherLocked(req.groupID, req.userID); !excluded {
				continue
			}
		}
		cancels = append(cancels, req.cancel)
	}
	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	return len(cancels)
}

// CancelRequest cancels a single running or waiting request by ID.
// It returns true if the request was found and had a cancel function.
func (e *Engine) CancelRequest(reqID uint64) bool {
	return e.cancelRequest(reqID, "")
}

// CancelUserRequest cancels a single running or waiting request owned by userID.
// It returns true only if the request exists, belongs to userID, and has a cancel function.
func (e *Engine) CancelUserRequest(userID string, reqID uint64) bool {
	if userID == "" {
		return false
	}

	return e.cancelRequest(reqID, userID)
}

func (e *Engine) cancelRequest(reqID uint64, ownerUserID string) bool {
	e.mu.Lock()

	if req, ok := e.active[reqID]; ok {
		cancel := req.cancel
		allowed := ownerUserID == "" || req.userID == ownerUserID
		e.mu.Unlock()
		if cancel == nil || !allowed {
			return false
		}
		cancel()

		return true
	}
	defer e.mu.Unlock()

	for gid, list := range e.waiters {
		for _, w := range list {
			if w.id != reqID || (ownerUserID != "" && w.userID != ownerUserID) {
				continue
			}
			e.removeWaiterLocked(gid, w)
			w.ch <- admitResult{dec: requestAbortedDecision(ownerUserID)}
			e.dispatchLocked(gid, e.now())

			return true
		}
	}

	return false
}

// RecordSessionStats updates per-user and per-model session summaries for one completed or denied request.
func (e *Engine) RecordSessionStats(userID, model string, at time.Time, denied bool, tokens int64) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if at.IsZero() {
		at = e.now()
	}

	if userID != "" {
		if _, exists := e.cfg.Users[userID]; exists {
			e.userLastActive[userID] = at
			if !denied {
				e.userSessionReqs[userID]++
				e.userSessionToks[userID] += tokens
			}
		}
	}

	if !denied && model != "" {
		e.modelLastUsed[model] = at
	}
}

// RecordUpstreamHealth stores the result of the latest upstream /v1/models check.
func (e *Engine) RecordUpstreamHealth(healthy bool, modelCount int, errMsg string) {
	e.RecordNamedUpstreamHealth(
		"default",
		e.cfg.Upstream.Name,
		e.cfg.Upstream.Type,
		e.cfg.Upstream.URL,
		healthy,
		modelCount,
		errMsg,
	)
}

// RecordNamedUpstreamHealth stores the health result for one named upstream.
func (e *Engine) RecordNamedUpstreamHealth(
	id, name, upType, rawURL string,
	healthy bool,
	modelCount int,
	errMsg string,
) {
	e.mu.Lock()
	defer e.mu.Unlock()

	h := UpstreamHealth{
		Healthy:    healthy,
		LastCheck:  e.now(),
		LastError:  errMsg,
		ModelCount: modelCount,
	}

	if id == "" || id == "default" {
		id = "default"
		e.upstream = h
	}

	e.upstreamHealth[id] = NamedUpstreamHealth{
		ID:             id,
		Name:           name,
		Type:           upType,
		URL:            rawURL,
		UpstreamHealth: h,
	}
}

func (e *Engine) dispatchAllLocked() {
	now := e.now()
	for _, g := range e.groups {
		e.dispatchLocked(g.ID, now)
	}
}

func (e *Engine) maintenanceDeniedDecisionLocked() Decision {
	return Decision{
		HTTPStatus:  http.StatusServiceUnavailable,
		Reason:      "maintenance",
		Message:     formatMaintenanceDenied(e.state.MaintenanceReason),
		AvailableAt: -1,
		NoRetry:     true,
	}
}

// SetMaintenance toggles maintenance drain mode (persisted in state.yaml).
// When enabled, no new inference requests are admitted while active requests finish cleanly,
// and parked queued requests are immediately rejected.
func (e *Engine) SetMaintenance(enabled bool, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	prevEnabled := e.state.Maintenance
	prevReason := e.state.MaintenanceReason

	e.state.Maintenance = enabled
	if enabled {
		e.state.MaintenanceReason = sanitizeReason(reason)
	} else {
		e.state.MaintenanceReason = ""
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.Maintenance = prevEnabled
		e.state.MaintenanceReason = prevReason

		return err
	}

	if enabled {
		e.dispatchAllLocked() // denies the waiting requests
	}

	return nil
}

// SetGroupCapacity persists runtime concurrency and queue overrides for groupID.
// A zero queueTimeout turns the queue off, and nil keeps the current one.
// When the requested values match the configured defaults, the override entry is removed.
// After persistence succeeds, parked waiters in the group are immediately dispatched.
func (e *Engine) SetGroupCapacity(groupID string, maxConc int, newTimeout *time.Duration) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid := strings.ToLower(strings.TrimSpace(groupID))
	cfgGroup, ok := e.groupMap[gid]
	if !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	current, _ := e.effectiveGroupLocked(gid)
	queueTimeout := current.QueueTimeout
	if newTimeout != nil {
		queueTimeout = *newTimeout
	}
	if err := validateGroupCapacity(maxConc, queueTimeout); err != nil {
		return err
	}

	if e.state.GroupCapacityOverrides == nil {
		e.state.GroupCapacityOverrides = make(map[string]GroupCapacityOverride)
	}

	prevOv, hadPrev := e.state.GroupCapacityOverrides[gid]
	if maxConc == cfgGroup.MaxConcurrentRequests && queueTimeout == cfgGroup.QueueTimeout {
		delete(e.state.GroupCapacityOverrides, gid)
	} else {
		ov := GroupCapacityOverride{MaxConcurrentRequests: maxConc}
		if queueTimeout != cfgGroup.QueueTimeout { // otherwise a later change in the config applies
			ov.QueueTimeout = queueTimeout.String()
		}
		e.state.GroupCapacityOverrides[gid] = ov
	}

	if err := e.saveStateLocked(); err != nil {
		if hadPrev {
			e.state.GroupCapacityOverrides[gid] = prevOv
		} else {
			delete(e.state.GroupCapacityOverrides, gid)
		}

		return err
	}

	e.dispatchLocked(gid, e.now())

	return nil
}

// ResetGroupCapacity removes any runtime capacity override for groupID so configured limits apply again.
// It is idempotent for known groups and returns ErrGroupNotFound for unknown groups.
func (e *Engine) ResetGroupCapacity(groupID string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	gid := strings.ToLower(strings.TrimSpace(groupID))
	if _, ok := e.groupMap[gid]; !ok {
		return fmt.Errorf("%w %q", ErrGroupNotFound, gid)
	}

	prevOv, hadPrev := e.state.GroupCapacityOverrides[gid]
	if !hadPrev {
		return nil
	}

	delete(e.state.GroupCapacityOverrides, gid)
	if err := e.saveStateLocked(); err != nil {
		e.state.GroupCapacityOverrides[gid] = prevOv

		return err
	}

	e.dispatchLocked(gid, e.now())

	return nil
}

// Errors returned by Engine methods, so callers can tell the reasons apart.
var (
	// ErrUnknownUser is returned when a User ID is not configured.
	ErrUnknownUser = errors.New("unknown user")
	// ErrUnknownBudget is returned when a budget ID is not configured.
	ErrUnknownBudget = errors.New("unknown budget")
	// ErrGroupRequired is returned when a multi-group mutation omits the target group.
	ErrGroupRequired = errors.New("group is required when multiple groups are configured")
	// ErrGroupNotFound is returned when a mutation targets an unknown group ID.
	ErrGroupNotFound = errors.New("unknown group")
	// ErrInvalidCapacity is returned when a group capacity or queue override is invalid.
	ErrInvalidCapacity = errors.New("invalid group capacity")
	// ErrUnknownModel is returned when pruning a Model that is not stored.
	ErrUnknownModel = errors.New("unknown model")
	// ErrModelInUse is returned when pruning a Model that the Upstream still advertises.
	ErrModelInUse = errors.New("model is currently active upstream")
	// ErrCallerPaused is returned when a paused user attempts to create a portal API key.
	ErrCallerPaused = errors.New("caller is paused")
	// ErrUnknownClient is returned when a mutation targets a Client that does not exist.
	ErrUnknownClient = errors.New("unknown client")
)

func (e *Engine) userHasEnabledModelInGroupLocked(userID, groupID string) bool {
	if e.cfg.Users[userID].Role == config.RoleAdmin {
		return true
	}
	if len(e.discoveredModels) == 0 {
		return !e.isMultiGroup()
	}

	for _, m := range e.discoveredModels {
		if !e.isModelAllowedForUserLocked(userID, m) {
			continue
		}
		if e.modelInGroupLocked(m, groupID) {
			return true
		}
	}

	return false
}

func (e *Engine) modelInGroupLocked(model, groupID string) bool {
	if groupID == "" {
		return true
	}
	if candidates := e.modelUpstreamLists[model]; len(candidates) > 0 {
		for _, uid := range candidates {
			if e.upstreamGroups[uid] == groupID {
				return true
			}
		}

		return false
	}
	if uid := e.modelUpstreams[model]; uid != "" {
		return e.upstreamGroups[uid] == groupID
	}

	return !e.isMultiGroup() || groupID == e.soleGroupID()
}

func (e *Engine) eligibleGroupsForUserLocked(uid string) []config.NamedGroup {
	if !e.isMultiGroup() || e.cfg.Users[uid].Role == config.RoleAdmin || len(e.discoveredModels) == 0 {
		return e.groups
	}

	out := make([]config.NamedGroup, 0, len(e.groups))
	for _, g := range e.groups {
		if e.userHasEnabledModelInGroupLocked(uid, g.ID) {
			out = append(out, g)
		}
	}
	if len(out) == 0 {
		return e.groups
	}

	return out
}

// ModelAccessChecker returns a thread-safe snapshot predicate that evaluates whether userID
// may access any model ID, including historical models no longer currently advertised.
func (e *Engine) ModelAccessChecker(userID string) func(model string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	u, ok := e.cfg.Users[userID]
	if !ok {
		return func(string) bool { return false }
	}

	if u.Role == config.RoleAdmin {
		return func(string) bool { return true }
	}

	memberEnabled := maps.Clone(e.state.ModelMemberEnabled)
	defaultAllow := e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
	overrides := make(map[string]ModelAccess)
	for _, rule := range e.state.UserModelAccess {
		if rule.User == userID {
			overrides[rule.Model] = rule.Access
		}
	}

	return func(model string) bool {
		if access, hasOverride := overrides[model]; hasOverride {
			return access == ModelAccessAllow
		}
		if enabled, hasEntry := memberEnabled[model]; hasEntry {
			return enabled
		}

		return defaultAllow
	}
}

// AllowedModelsForUser returns the subset of discovered models that userID may access.
func (e *Engine) AllowedModelsForUser(userID string) map[string]bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	allowed := make(map[string]bool, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		if e.isModelAllowedForUserLocked(userID, m) {
			allowed[m] = true
		}
	}

	return allowed
}

func formatPreset(d time.Duration) string {
	if d%time.Hour == 0 {
		return fmt.Sprintf("%dh", int(d/time.Hour))
	}

	return d.String()
}

// SetUserPause sets or clears a user's pause state.
// Pass preset == "off" to resume immediately, duration > 0 for a timed pause,
// or duration <= 0 for an indefinite pause.
func (e *Engine) SetUserPause(userID string, duration time.Duration, preset string) error {
	return e.SetUserPauseWithReason(userID, duration, preset, "")
}

// SetUserPauseWithReason sets or clears a user's pause state with an optional reason note.
func (e *Engine) SetUserPauseWithReason(userID string, duration time.Duration, preset, reason string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}

	cleanReason := sanitizeReason(reason)
	prev, existed := e.state.UserPauses[userID]
	prevLevels := e.state.AccessLevels
	switch {
	case preset == "off":
		delete(e.state.UserPauses, userID)
	case duration > 0:
		until := e.now().Add(duration)
		p := preset
		if p == "" {
			p = formatPreset(duration)
		}
		e.state.UserPauses[userID] = &UserPause{Until: &until, Preset: p, Reason: cleanReason}
	default:
		e.state.UserPauses[userID] = &UserPause{Preset: "indef", Reason: cleanReason}
	}

	if preset != "off" {
		prevLevels = e.dropAccessLevelsLocked(func(_, uid string, al UserAccessLevel) bool {
			return uid == userID && al.Level.aboveNormal()
		})
	}

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.UserPauses[userID] = prev
		} else {
			delete(e.state.UserPauses, userID)
		}
		e.state.AccessLevels = prevLevels

		return err
	}

	e.dispatchAllLocked()

	return nil
}

// SetModelMemberEnabled toggles member access for one discovered Model.
func (e *Engine) SetModelMemberEnabled(model string, enabled bool) error {
	return e.SetModelMemberEnabledWithOptions(model, enabled, false)
}

// SetModelMemberEnabledWithOptions toggles member access for one discovered Model and optionally clears per-user overrides.
func (e *Engine) SetModelMemberEnabledWithOptions(model string, enabled, clearOverrides bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	// Only discovered models can be toggled, so a typo is an error instead of a stored stale entry.
	if !slices.Contains(e.discoveredModels, model) {
		return fmt.Errorf("%w %q", ErrUnknownModel, model)
	}

	prev, existed := e.state.ModelMemberEnabled[model]
	prevChangedAt, hadChangedAt := e.state.ModelMemberChangedAt[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	e.state.ModelMemberEnabled[model] = enabled
	if !existed || prev != enabled {
		e.state.ModelMemberChangedAt[model] = e.now().UTC()
	}
	if clearOverrides && len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				return r.Model == model
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		if existed {
			e.state.ModelMemberEnabled[model] = prev
		} else {
			delete(e.state.ModelMemberEnabled, model)
		}
		if hadChangedAt {
			e.state.ModelMemberChangedAt[model] = prevChangedAt
		} else {
			delete(e.state.ModelMemberChangedAt, model)
		}
		e.state.UserModelAccess = prevRules

		return err
	}

	e.dispatchAllLocked()

	return nil
}

// SetAllModelsMemberEnabled sets member access for every currently discovered model at once.
func (e *Engine) SetAllModelsMemberEnabled(enabled bool) error {
	return e.SetAllModelsMemberEnabledWithOptions(enabled, false)
}

// SetAllModelsMemberEnabledWithOptions sets member access for all discovered models and optionally clears overrides.
func (e *Engine) SetAllModelsMemberEnabledWithOptions(enabled, clearOverrides bool) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(e.discoveredModels) == 0 {
		return nil
	}

	prev := maps.Clone(e.state.ModelMemberEnabled)
	prevChangedAt := maps.Clone(e.state.ModelMemberChangedAt)
	prevRules := slices.Clone(e.state.UserModelAccess)
	now := e.now().UTC()
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		if old, existed := e.state.ModelMemberEnabled[m]; !existed || old != enabled {
			e.state.ModelMemberChangedAt[m] = now
		}
		e.state.ModelMemberEnabled[m] = enabled
		discovered[m] = struct{}{}
	}
	if clearOverrides && len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				_, ok := discovered[r.Model]
				return ok
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.ModelMemberEnabled = prev
		e.state.ModelMemberChangedAt = prevChangedAt
		e.state.UserModelAccess = prevRules

		return err
	}

	e.dispatchAllLocked()

	return nil
}

// SetUserModelAccessBatch atomically applies one or more per-user per-model allow/deny/inherit rules.
func (e *Engine) SetUserModelAccessBatch(rules []UserModelAccessRule) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if len(rules) == 0 {
		return nil
	}

	merged := make(map[userModelKey]ModelAccess, len(e.state.UserModelAccess)+len(rules))
	for _, r := range e.state.UserModelAccess {
		merged[userModelKey{user: r.User, model: r.Model}] = r.Access
	}

	for _, r := range rules {
		user := strings.TrimSpace(r.User)
		model := r.Model
		if _, ok := e.cfg.Users[user]; !ok {
			return fmt.Errorf("%w %q", ErrUnknownUser, user)
		}

		if model == "" {
			return errors.New("model must not be empty")
		}

		if _, known := e.state.ModelMemberEnabled[model]; !known && !slices.Contains(e.discoveredModels, model) {
			return fmt.Errorf("%w %q", ErrUnknownModel, model)
		}

		key := userModelKey{user: user, model: model}
		switch r.Access {
		case ModelAccessInherit:
			delete(merged, key)
		case ModelAccessAllow, ModelAccessDeny:
			merged[key] = r.Access
		default:
			return fmt.Errorf("invalid model access %q", r.Access)
		}
	}

	next := make([]UserModelAccessRule, 0, len(merged))
	for k, access := range merged {
		next = append(next, UserModelAccessRule{User: k.user, Model: k.model, Access: access})
	}

	prevRules := e.state.UserModelAccess
	e.state.UserModelAccess = normalizeUserModelAccess(next)

	if err := e.saveStateLocked(); err != nil {
		e.state.UserModelAccess = prevRules

		return err
	}

	e.dispatchAllLocked()

	return nil
}

// PruneModel removes a stale (no longer discovered) model from persisted state.
func (e *Engine) PruneModel(model string) error {
	e.mu.Lock()
	defer e.mu.Unlock()

	if model == "" {
		return errors.New("model must not be empty")
	}

	if slices.Contains(e.discoveredModels, model) {
		return fmt.Errorf("%w: %q", ErrModelInUse, model)
	}

	prev, existed := e.state.ModelMemberEnabled[model]
	if !existed {
		return fmt.Errorf("%w %q", ErrUnknownModel, model)
	}

	prevChangedAt, hadChangedAt := e.state.ModelMemberChangedAt[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	delete(e.state.ModelMemberEnabled, model)
	delete(e.state.ModelMemberChangedAt, model)
	if len(e.state.UserModelAccess) > 0 {
		e.state.UserModelAccess = slices.DeleteFunc(
			slices.Clone(e.state.UserModelAccess),
			func(r UserModelAccessRule) bool {
				return r.Model == model
			},
		)
	}

	if err := e.saveStateLocked(); err != nil {
		e.state.ModelMemberEnabled[model] = prev
		if hadChangedAt {
			e.state.ModelMemberChangedAt[model] = prevChangedAt
		}
		e.state.UserModelAccess = prevRules

		return err
	}

	return nil
}

// UpdateDiscoveredModels replaces the upstream-present model list while keeping defaults for new models.
func (e *Engine) UpdateDiscoveredModels(models []string) {
	meta := make([]DiscoveredModel, 0, len(models))
	for _, id := range models {
		meta = append(meta, DiscoveredModel{ID: id})
	}

	e.UpdateDiscoveredModelsWithMeta(meta)
}

// UpdateDiscoveredModelsWithMeta replaces discovered models and stores their normalized kind and upstream metadata.
func (e *Engine) UpdateDiscoveredModelsWithMeta(models []DiscoveredModel) {
	e.UpdateDiscoveredModelsWithRoutes(models, nil)
}

// UpdateDiscoveredModelsWithRoutes replaces discovered models, metadata, and ordered upstream candidate lists.
func (e *Engine) UpdateDiscoveredModelsWithRoutes(models []DiscoveredModel, routes map[string][]string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	kinds := make(map[string]string, len(models))
	upstreams := make(map[string]string, len(models))
	upstreamLists := make(map[string][]string, len(models))
	contextWindows := make(map[string]int, len(models))
	fixedContexts := make(map[string]int, len(models))
	capabilities := make(map[string]config.ModelCapabilities)

	for _, dm := range models {
		id := dm.ID // Kept exactly as reported, since clients and the proxy look models up by this name.
		if id == "" {
			continue
		}

		if _, exists := seen[id]; exists {
			continue
		}

		seen[id] = struct{}{}
		out = append(out, id)

		if k := config.NormalizeModelKind(dm.Kind); k != "" {
			kinds[id] = k
		}

		if u := strings.TrimSpace(dm.Upstream); u != "" {
			upstreams[id] = u
		}

		if cands := routes[id]; len(cands) > 0 {
			upstreamLists[id] = slices.Clone(cands)
		} else if u := strings.TrimSpace(dm.Upstream); u != "" {
			upstreamLists[id] = []string{u}
		}

		if dm.ContextWindow > 0 {
			contextWindows[id] = dm.ContextWindow
			if dm.ContextFixed {
				fixedContexts[id] = dm.ContextWindow
			}
		}

		if dm.Capabilities.HasAny() {
			capabilities[id] = dm.Capabilities
		}
	}

	slices.Sort(out)
	e.discoveredModels = out
	e.modelKinds = kinds
	e.modelUpstreams = upstreams
	e.modelUpstreamLists = upstreamLists
	e.modelContextWindows = contextWindows
	e.modelFixedContexts = fixedContexts
	e.modelCapabilities = capabilities

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.ModelMemberChangedAt == nil {
		e.state.ModelMemberChangedAt = make(map[string]time.Time)
	}

	defaultAllow := e.cfg.Policy.DefaultMemberAccess == config.MemberAccessAllow
	changed := false

	for _, m := range out {
		if _, exists := e.state.ModelMemberEnabled[m]; !exists {
			e.state.ModelMemberEnabled[m] = defaultAllow
			changed = true
		}
	}

	if changed {
		_ = e.saveStateLocked()
	}
}

// IsModelAllowedForUser reports whether a model should be visible in GET /v1/models for userID.
func (e *Engine) IsModelAllowedForUser(userID, model string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.isModelAllowedForUserLocked(userID, model)
}

func (e *Engine) earliestAvailableInGroupLocked(groupID, userID string, now time.Time) int64 {
	if e.state.Maintenance {
		return -1
	}

	var maxUntil int64

	if holder, _, excluded := e.exclusiveOfOtherLocked(groupID, userID); excluded {
		maxUntil = e.state.AccessLevels[groupID][holder].Until.Unix()
	}

	if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
		if until == nil {
			return -1
		}

		maxUntil = max(maxUntil, until.Unix())
	}

	return maxUntil
}

func (e *Engine) earliestAvailableLocked(userID string, now time.Time) int64 {
	if !e.isMultiGroup() {
		return e.earliestAvailableInGroupLocked(e.soleGroupID(), userID, now)
	}

	if e.state.Maintenance {
		return -1
	}

	// Return the earliest time any group becomes available for this user.
	var earliest int64
	hasFinite := false
	for _, g := range e.eligibleGroupsForUserLocked(userID) {
		avail := e.earliestAvailableInGroupLocked(g.ID, userID, now)
		if avail == 0 {
			return 0
		}
		if avail > 0 && (!hasFinite || avail < earliest) {
			earliest = avail
			hasFinite = true
		}
	}

	if hasFinite {
		return earliest
	}

	return -1
}

// Snapshot returns a consistent point-in-time view of all policy and activity state.
func (e *Engine) Snapshot() Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	primaryGroup := e.soleGroupID()
	snap := Snapshot{
		Now:                   now,
		DiscoveredModels:      slices.Clone(e.discoveredModels),
		StaleModels:           e.staleModelsLocked(),
		ModelMemberEnabled:    make(map[string]bool, len(e.discoveredModels)),
		ModelMemberChangedAt:  maps.Clone(e.state.ModelMemberChangedAt),
		ModelKinds:            maps.Clone(e.modelKinds),
		ModelContextWindows:   maps.Clone(e.modelContextWindows),
		ModelFixedContexts:    maps.Clone(e.modelFixedContexts),
		ModelCapabilities:     maps.Clone(e.modelCapabilities),
		ModelUpstreams:        maps.Clone(e.modelUpstreams),
		ModelUpstreamLists:    cloneStringSliceMap(e.modelUpstreamLists),
		UserModelAccess:       slices.Clone(e.state.UserModelAccess),
		ModelLastUsed:         maps.Clone(e.modelLastUsed),
		ActiveRequests:        make(map[ActiveKey]int),
		ActiveSecondsTotal:    make(map[ActiveKey]float64, len(e.completedSeconds)+len(e.active)),
		TotalActiveInFlight:   len(e.active),
		CountedActiveInFlight: e.countedActiveInGroupLocked(primaryGroup),
		MaxConcurrentRequests: e.groupMaxConcurrentLocked(primaryGroup),
		Upstream:              e.upstream,
	}

	for _, m := range e.discoveredModels {
		snap.ModelMemberEnabled[m] = e.isModelEnabledForMemberLocked(m)
	}

	maps.Copy(snap.ActiveSecondsTotal, e.completedSeconds)
	activeByUser := e.populateActiveLocked(&snap, now)
	e.populateGroupsLocked(&snap)
	e.populateUsersLocked(&snap, activeByUser, now)
	e.populateUpstreamsLocked(&snap)
	e.populateRuntimeLocked(&snap)
	if len(e.upstreamDefaultKinds) > 0 {
		for _, m := range snap.DiscoveredModels {
			if snap.ModelKinds[m] != "" {
				continue
			}
			if dk := e.upstreamDefaultKinds[snap.ModelUpstreams[m]]; dk != "" {
				if snap.ModelKinds == nil {
					snap.ModelKinds = make(map[string]string)
				}
				snap.ModelKinds[m] = dk
			}
		}
	}

	return snap
}

func cloneStringSliceMap(in map[string][]string) map[string][]string {
	if len(in) == 0 {
		return nil
	}

	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = slices.Clone(v)
	}

	return out
}

func (e *Engine) populateUpstreamsLocked(snap *Snapshot) {
	if len(e.upstreamHealth) == 0 {
		return
	}

	ids := make([]string, 0, len(e.upstreamHealth))
	for id := range e.upstreamHealth {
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

	snap.Upstreams = make([]NamedUpstreamHealth, 0, len(ids))
	allHealthy := true
	totalModels := 0
	var latest time.Time
	var errs []string

	for _, id := range ids {
		entry := e.upstreamHealth[id]
		snap.Upstreams = append(snap.Upstreams, entry)
		if !entry.Healthy {
			allHealthy = false
			if entry.LastError != "" {
				label := entry.Name
				if label == "" {
					label = id
				}
				errs = append(errs, label+": "+entry.LastError)
			}
		}
		totalModels += entry.ModelCount
		if entry.LastCheck.After(latest) {
			latest = entry.LastCheck
		}
	}

	snap.Upstream = UpstreamHealth{
		Healthy:    allHealthy,
		LastCheck:  latest,
		LastError:  strings.Join(errs, " | "),
		ModelCount: totalModels,
	}
}

func (e *Engine) staleModelsLocked() []string {
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		discovered[m] = struct{}{}
	}

	var stale []string
	for m := range e.state.ModelMemberEnabled {
		if _, ok := discovered[m]; !ok {
			stale = append(stale, m)
		}
	}

	slices.Sort(stale)

	return stale
}

func (e *Engine) populateActiveLocked(snap *Snapshot, now time.Time) map[string]map[string]struct{} {
	activeByUser := make(map[string]map[string]struct{})
	reqList := make([]ActiveRequestSnapshot, 0, len(e.active))

	for _, req := range e.active {
		key := ActiveKey{User: req.userID, Client: req.metricsClientID, Model: req.model}
		snap.ActiveRequests[key]++

		if elapsed := now.Sub(req.startedAt).Seconds(); elapsed > 0 {
			snap.ActiveSecondsTotal[key] += elapsed
		}

		if activeByUser[req.userID] == nil {
			activeByUser[req.userID] = make(map[string]struct{})
		}

		activeByUser[req.userID][req.model] = struct{}{}
		var firstTokAt time.Time
		if ns := req.firstTokenUnixNs.Load(); ns > 0 {
			firstTokAt = time.Unix(0, ns).UTC()
		}
		streamed := req.streamedTokens.Load()
		if streamed > 0 || !firstTokAt.IsZero() {
			snap.LiveStreamingRequests++
			snap.LiveStreamedTokens += streamed
		}
		reqList = append(reqList, ActiveRequestSnapshot{
			ID:             req.id,
			UserID:         req.userID,
			UserName:       req.userName,
			ClientID:       req.clientID,
			Model:          req.model,
			Group:          req.groupID,
			Upstream:       req.upstreamID,
			StartedAt:      req.startedAt,
			FirstTokenAt:   firstTokAt,
			StreamedTokens: streamed,
		})
	}

	slices.SortFunc(reqList, func(a, b ActiveRequestSnapshot) int {
		if a.StartedAt.Before(b.StartedAt) {
			return -1
		}

		if a.StartedAt.After(b.StartedAt) {
			return 1
		}

		if a.ID < b.ID {
			return -1
		}

		if a.ID > b.ID {
			return 1
		}

		return 0
	})
	snap.ActiveRequestList = reqList

	var queued []QueuedRequestSnapshot
	for gid, list := range e.waiters {
		for _, w := range list {
			queued = append(queued, QueuedRequestSnapshot{
				ID:        w.id,
				UserID:    w.userID,
				UserName:  w.userName,
				ClientID:  w.clientID,
				Model:     w.model,
				Group:     gid,
				Upstream:  w.opts.Upstream,
				QueuedAt:  w.queuedAt,
				TimeoutAt: w.timeoutAt,
				Reason:    w.reason,
			})
		}
	}
	slices.SortFunc(queued, func(a, b QueuedRequestSnapshot) int {
		if a.QueuedAt.Before(b.QueuedAt) {
			return -1
		}
		if a.QueuedAt.After(b.QueuedAt) {
			return 1
		}
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}

		return 0
	})
	snap.QueuedRequests = queued

	return activeByUser
}

func (e *Engine) buildGroupSnapshotLocked(g config.NamedGroup) GroupSnapshot {
	eff, ok := e.effectiveGroupLocked(g.ID)
	if !ok {
		eff = g
	}
	_, overridden := e.state.GroupCapacityOverrides[g.ID]

	gs := GroupSnapshot{
		ID:                    eff.ID,
		Name:                  eff.Name,
		MaxConcurrentRequests: eff.MaxConcurrentRequests,
		QueueTimeout:          eff.QueueTimeout,
		TurnDuration:          eff.TurnDuration,
		CapacityOverridden:    overridden,
		CountedActiveInFlight: e.countedActiveInGroupLocked(eff.ID),
		TotalActiveInFlight:   e.totalActiveInGroupLocked(eff.ID),
		QueuedRequests:        len(e.waiters[eff.ID]),
	}

	gs.AccessLevels = e.accessLevelStatusesLocked(g.ID)

	return gs
}

func (e *Engine) populateGroupsLocked(snap *Snapshot) {
	snap.Maintenance = e.state.Maintenance
	snap.MaintenanceReason = e.state.MaintenanceReason

	snap.Groups = make([]GroupSnapshot, 0, len(e.groups))
	for _, g := range e.groups {
		snap.Groups = append(snap.Groups, e.buildGroupSnapshotLocked(g))
	}

	if len(snap.Groups) == 0 {
		return
	}

	primary := snap.Groups[0]
	snap.AccessLevels = primary.AccessLevels
	snap.MaxConcurrentRequests = primary.MaxConcurrentRequests
	snap.CountedActiveInFlight = primary.CountedActiveInFlight
}

func (e *Engine) populateUsersLocked(
	snap *Snapshot,
	activeByUser map[string]map[string]struct{},
	now time.Time,
) {
	clientsByUser := make(map[string][]ClientSummary)
	for cid, cl := range e.cfg.Clients {
		clientsByUser[cl.User] = append(clientsByUser[cl.User], ClientSummary{ID: cid})
	}
	for cid, rc := range e.state.RuntimeClients {
		if e.suppressedClientIDs[cid] {
			continue
		}
		clientsByUser[rc.User] = append(clientsByUser[rc.User], ClientSummary{
			ID: cid,
			Key: &ClientKeySummary{
				Name:      rc.Name,
				Prefix:    rc.Prefix,
				CreatedAt: rc.CreatedAt,
			},
		})
	}

	for uid := range clientsByUser {
		slices.SortFunc(clientsByUser[uid], func(a, b ClientSummary) int {
			return strings.Compare(a.ID, b.ID)
		})
	}

	snap.GroupUserAccess = make(map[string]map[string]AccessState, len(e.groups))
	for _, g := range e.groups {
		m := make(map[string]AccessState, len(e.cfg.Users))
		for _, uid := range e.cfg.SortedUserIDs() {
			m[uid] = e.userAccessStateInGroupLocked(g.ID, uid, now)
		}
		snap.GroupUserAccess[g.ID] = m
	}

	for _, uid := range e.cfg.SortedUserIDs() {
		u := e.cfg.Users[uid]
		p := e.state.UserPauses[uid]
		state := e.userAccessStateLocked(uid, now)

		models := make([]string, 0, len(activeByUser[uid]))
		for m := range activeByUser[uid] {
			models = append(models, m)
		}

		slices.Sort(models)

		var pausePreset string
		var pauseUntil *time.Time
		var pauseReason string
		if p != nil {
			pausePreset = p.Preset
			pauseUntil = p.Until
			pauseReason = p.Reason
		}

		snap.Users = append(snap.Users, UserSnapshot{
			ID:              uid,
			Name:            u.Name,
			Role:            u.Role,
			AccessState:     state,
			AvailableAt:     e.earliestAvailableLocked(uid, now),
			PausePreset:     pausePreset,
			PauseUntil:      pauseUntil,
			PauseReason:     pauseReason,
			Provisioned:     e.provisionedUsers[uid],
			ActiveModels:    models,
			Clients:         clientsByUser[uid],
			LastActive:      e.userLastActive[uid],
			SessionRequests: e.userSessionReqs[uid],
			SessionTokens:   e.userSessionToks[uid],
			Budgets:         e.userBudgetStatusesLocked(uid, now, true),
		})
	}
}

func (e *Engine) userAccessStateInGroupLocked(groupID, uid string, now time.Time) AccessState {
	if _, _, excluded := e.exclusiveOfOtherLocked(groupID, uid); excluded {
		return AccessDeniedExclusive
	}

	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}

		return AccessDeniedBlockedIndef
	}

	switch e.userLevelLocked(groupID, uid) {
	case AccessLevelLow:
		return AccessLow
	case AccessLevelHigh:
		return AccessHigh
	case AccessLevelTop:
		return AccessTop
	case AccessLevelExclusive:
		return AccessExclusive
	case AccessLevelNormal:
	}

	return AccessAllowed
}

func (e *Engine) userAccessStateLocked(uid string, now time.Time) AccessState {
	if !e.isMultiGroup() {
		return e.userAccessStateInGroupLocked(e.soleGroupID(), uid, now)
	}

	eligible := e.eligibleGroupsForUserLocked(uid)
	var firstDenied, bestState AccessState
	var earliestFinite int64
	hasFinite := false
	hasDenied := false
	best := AccessLevel("")
	for _, g := range eligible {
		st := e.userAccessStateInGroupLocked(g.ID, uid, now)
		switch st {
		case AccessAllowed, AccessLow, AccessHigh, AccessTop, AccessExclusive:
			if l := e.userLevelLocked(g.ID, uid); l.rank() > best.rank() {
				best, bestState = l, st
			}
		case AccessDeniedExclusive, AccessDeniedBlocked, AccessDeniedBlockedIndef:
			avail := e.earliestAvailableInGroupLocked(g.ID, uid, now)
			if !hasDenied || (avail > 0 && (!hasFinite || avail < earliestFinite)) {
				firstDenied = st
				hasDenied = true
				if avail > 0 {
					earliestFinite = avail
					hasFinite = true
				}
			}
		}
	}

	if best != "" {
		return bestState
	}
	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}
		return AccessDeniedBlockedIndef
	}
	if hasDenied {
		return firstDenied
	}

	return AccessAllowed
}

func buildModelInfo(mc config.ModelConfig) (ModelInfo, bool) {
	if mc.URL == "" && len(mc.Tags) == 0 && !mc.Scores.HasAny() {
		return ModelInfo{}, false
	}

	mi := ModelInfo{URL: config.RedactURLKeepQuery(mc.URL)}
	if len(mc.Tags) > 0 {
		mi.Tags = slices.Clone(mc.Tags)
	}

	if mc.Scores.HasAny() {
		sc := mc.Scores
		mi.Scores = &sc
	}

	return mi, true
}

// StatusForUser returns the caller's own effective availability and allowed models.
func (e *Engine) StatusForUser(userID, clientID string) UserStatus {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	u := e.cfg.Users[userID]
	var snap Snapshot
	e.populateGroupsLocked(&snap)
	access := e.userAccessStateLocked(userID, now)
	availUnix := e.earliestAvailableLocked(userID, now)

	models := make([]string, 0, len(e.discoveredModels))
	var modelInfo map[string]ModelInfo
	for _, m := range e.discoveredModels {
		if !e.isModelAllowedForUserLocked(userID, m) {
			continue
		}

		models = append(models, m)
		if mi, ok := buildModelInfo(e.cfg.Models[m]); ok {
			if modelInfo == nil {
				modelInfo = make(map[string]ModelInfo)
			}

			modelInfo[m] = mi
		}
	}

	out := UserStatus{
		User:      u.Name,
		Client:    clientID,
		Role:      string(u.Role),
		Models:    models,
		ModelInfo: modelInfo,
		Budgets:   e.userBudgetStatusesLocked(userID, now, true),
	}
	if maxConc := e.groupMaxConcurrentLocked(e.soleGroupID()); maxConc > 0 {
		active := e.countedActiveInGroupLocked(e.soleGroupID())
		out.MaxConcurrentRequests = maxConc
		out.ActiveRequests = &active
	}

	if e.isMultiGroup() {
		eligible := e.eligibleGroupsForUserLocked(userID)
		out.Groups = make([]UserGroupStatus, 0, len(eligible))
		for _, g := range eligible {
			out.Groups = append(out.Groups, e.buildUserGroupStatusLocked(g, userID, now))
		}
	}

	if e.state.Maintenance {
		out.Status = "maintenance"
		out.Available = false
		out.Reason = e.state.MaintenanceReason
		out.Indefinite = true

		return out
	}

	primarySnap := e.resolvePrimaryStatusSnapshotLocked(snap, userID, access, now)
	isAdmin := e.cfg.Users[userID].Role == config.RoleAdmin
	applyStatusAccess(&out, primarySnap, access, e.state.UserPauses[userID], isAdmin)

	if out.Available {
		if blocked, bs, bAvail := e.checkBudgetsLocked(userID, now); blocked {
			out.Status = "budget_exhausted"
			out.Available = false
			out.Reason = bs.Label + " exhausted"
			if bAvail > 0 {
				ts := time.Unix(bAvail, 0).UTC().Format(time.RFC3339)
				out.AvailableAt = &ts
			}

			return out
		}
	}

	if !out.Available {
		if availUnix > 0 {
			if blocked, _, bAvail := e.checkBudgetsLocked(userID, now); blocked && bAvail > availUnix {
				availUnix = bAvail
			}
		}
		switch {
		case availUnix < 0:
			out.Indefinite = true
		case availUnix > 0:
			ts := time.Unix(availUnix, 0).UTC().Format(time.RFC3339)
			out.AvailableAt = &ts
		}
	}

	return out
}

func (e *Engine) resolvePrimaryStatusSnapshotLocked(
	snap Snapshot,
	userID string,
	access AccessState,
	now time.Time,
) Snapshot {
	if !e.isMultiGroup() {
		return snap
	}
	for i := range snap.Groups {
		g := &snap.Groups[i]
		if e.userAccessStateInGroupLocked(g.ID, userID, now) == access {
			snap.AccessLevels = g.AccessLevels

			return snap
		}
	}

	return snap
}

func resolveAccessFields(
	access AccessState,
	levels []AccessLevelStatus,
	pause *UserPause,
	isAdmin bool,
) (status string, available bool, holder, reason string) {
	switch access {
	case AccessAllowed:
		return "available", true, "", ""
	case AccessLow:
		return string(AccessLevelLow), true, "", ""
	case AccessHigh:
		return string(AccessLevelHigh), true, "", ""
	case AccessTop:
		return string(AccessLevelTop), true, "", ""
	case AccessExclusive:
		return string(AccessLevelExclusive), true, "", ""
	case AccessDeniedExclusive:
		if isAdmin && len(levels) > 0 {
			holder = levels[0].UserName
		}

		return "exclusive_by_other", false, holder, ""
	case AccessDeniedBlocked, AccessDeniedBlockedIndef:
		if pause != nil {
			reason = pause.Reason
		}

		return "paused", false, "", reason
	default:
		return "", false, "", ""
	}
}

func applyStatusAccess(out *UserStatus, snap Snapshot, access AccessState, pause *UserPause, isAdmin bool) {
	out.Status, out.Available, out.Holder, out.Reason = resolveAccessFields(
		access, snap.AccessLevels, pause, isAdmin,
	)
}

func (e *Engine) buildUserGroupStatusLocked(g config.NamedGroup, userID string, now time.Time) UserGroupStatus {
	gs := e.buildGroupSnapshotLocked(g)
	ugs := UserGroupStatus{
		ID:   gs.ID,
		Name: gs.Name,
	}
	if gs.MaxConcurrentRequests > 0 {
		act := gs.CountedActiveInFlight
		ugs.MaxConcurrentRequests = gs.MaxConcurrentRequests
		ugs.ActiveRequests = &act
	}
	if e.state.Maintenance {
		ugs.Status = "maintenance"
		ugs.Available = false
		ugs.Reason = e.state.MaintenanceReason
		ugs.Indefinite = true
		return ugs
	}

	gAccess := e.userAccessStateInGroupLocked(g.ID, userID, now)
	gAvailUnix := e.earliestAvailableInGroupLocked(g.ID, userID, now)
	isAdmin := e.cfg.Users[userID].Role == config.RoleAdmin
	applyUserGroupAccess(&ugs, gs, gAccess, e.state.UserPauses[userID], isAdmin)
	if ugs.Available {
		if blocked, bs, bAvail := e.checkBudgetsLocked(userID, now); blocked {
			ugs.Status = "budget_exhausted"
			ugs.Available = false
			ugs.Reason = bs.Label + " exhausted"
			if bAvail > 0 {
				ts := time.Unix(bAvail, 0).UTC().Format(time.RFC3339)
				ugs.AvailableAt = &ts
			}
			return ugs
		}
	}
	if !ugs.Available && ugs.AvailableAt == nil {
		if gAvailUnix > 0 {
			if blocked, _, bAvail := e.checkBudgetsLocked(userID, now); blocked && bAvail > gAvailUnix {
				gAvailUnix = bAvail
			}
		}
		switch {
		case gAvailUnix < 0:
			ugs.Indefinite = true
		case gAvailUnix > 0:
			ts := time.Unix(gAvailUnix, 0).UTC().Format(time.RFC3339)
			ugs.AvailableAt = &ts
		}
	}

	return ugs
}

func applyUserGroupAccess(ugs *UserGroupStatus, gs GroupSnapshot, access AccessState, pause *UserPause, isAdmin bool) {
	ugs.Status, ugs.Available, ugs.Holder, ugs.Reason = resolveAccessFields(
		access, gs.AccessLevels, pause, isAdmin,
	)
}

func sanitizeReason(raw string) string {
	var b strings.Builder
	prevSpace := true
	runes := 0

	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			r = ' '
		}

		if r == ' ' {
			if prevSpace {
				continue
			}

			prevSpace = true
		} else {
			prevSpace = false
		}

		if runes >= 120 {
			break
		}

		b.WriteRune(r)
		runes++
	}

	return strings.TrimSpace(b.String())
}

func formatMaintenanceDenied(reason string) string {
	if reason != "" {
		return fmt.Sprintf("Server is in maintenance mode (%s)", reason)
	}

	return "Server is in maintenance mode"
}

func formatBlockedDenied(until *time.Time, reason string) string {
	var base string
	if until == nil {
		base = "Access is currently paused"
	} else {
		base = "Access is paused until " + until.UTC().Format(time.RFC3339)
	}

	if reason != "" {
		return fmt.Sprintf("%s (%s)", base, reason)
	}

	return base
}
