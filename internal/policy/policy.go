package policy

import (
	"bytes"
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

// AccessState is the fixed-label enum exported by kapi_pool_user_access_state{user,pool}.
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

// PoolCapacityOverride stores persisted runtime concurrency and queue overrides for one pool.
// Without a QueueTimeout the configured one applies, and "0s" turns the queue off.
type PoolCapacityOverride struct {
	MaxConcurrentRequests int    `yaml:"max_concurrent_requests"`
	QueueTimeout          string `yaml:"queue_timeout,omitempty"`
}

// stateVersion is the version of the state file. A file with another version stops the startup.
const stateVersion = 1

// PersistedState is atomically written to state.yaml.
type PersistedState struct {
	Version               int                                   `yaml:"version"`
	Maintenance           bool                                  `yaml:"maintenance,omitempty"`
	MaintenanceReason     string                                `yaml:"maintenance_reason,omitempty"`
	PoolCapacityOverrides map[string]PoolCapacityOverride       `yaml:"pool_capacity_overrides,omitempty"`
	UserPauses            map[string]*UserPause                 `yaml:"user_pauses,omitempty"`
	ModelMemberEnabled    map[string]bool                       `yaml:"model_member_enabled,omitempty"`
	ModelMemberChangedAt  map[string]time.Time                  `yaml:"model_member_changed_at,omitempty"`
	UserModelAccess       []UserModelAccessRule                 `yaml:"user_model_access,omitempty"`
	AccessLevels          map[string]map[string]UserAccessLevel `yaml:"access_levels,omitempty"`
	BudgetResetAt         map[string]time.Time                  `yaml:"budget_reset_at,omitempty"`
	BudgetEnforced        map[string]map[string]bool            `yaml:"budget_enforced,omitempty"` // by user and budget
	RuntimeUsers          map[string]RuntimeUser                `yaml:"runtime_users,omitempty"`
	RuntimeClients        map[string]RuntimeClient              `yaml:"runtime_clients,omitempty"`
	RemovedUsers          []string                              `yaml:"removed_users,omitempty"` // their history remains
	Announcements         map[string]Announcement               `yaml:"announcements,omitempty"`

	// The objects which admins add while kapi runs, with the same keys as in the config files.
	Upstreams        map[string]config.UpstreamConfig `yaml:"upstreams,omitempty"`
	DefaultUpstreams []string                         `yaml:"default_upstreams,omitempty"`
	Pools            map[string]config.PoolConfig     `yaml:"pools,omitempty"`
	Budgets          map[string]config.BudgetConfig   `yaml:"budgets,omitempty"`
	Models           map[string]config.ModelConfig    `yaml:"models,omitempty"`
}

type activeReq struct {
	id                uint64
	userID            string
	userName          string
	clientID          string
	metricsClientID   string
	model             string
	poolID            string
	startedAt         time.Time
	cancel            context.CancelFunc
	exemptConcurrency bool
	runAlone          bool // nothing else can start in the pool while this request runs
	firstTokenUnixNs  atomic.Int64
	streamedTokens    atomic.Int64
}

// SecondaryModel identifies an additional provider model named in a request (fallback, tool, or plugin).
type SecondaryModel struct {
	ID   string // resolved full model ID
	Sent string // name as sent by the client
}

// AdmitOptions controls per-request admission behavior.
type AdmitOptions struct {
	ExemptConcurrency bool
	BodyBytes         int
	OtherModels       []SecondaryModel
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
	DeniedModel          string // client-sent secondary model name when Reason is ReasonModelNotFound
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
	l.engine.dispatchLocked(l.req.poolID, now)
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
	Pool           string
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

// UpstreamSnapshot is an upstream with its latest health check.
type UpstreamSnapshot struct {
	UpstreamHealth

	ID   string
	Name string
	Type string
	URL  string
	Pool string
}

// PoolUserAccess is the access of a User to one Pool.
type PoolUserAccess struct {
	State       AccessState
	AvailableAt int64 // 0 = now, -1 = indefinite, >0 = unix seconds
}

// UserSnapshot is the evaluated state of one User at snapshot time.
type UserSnapshot struct {
	ID              string
	Name            string
	Role            config.Role
	PausePreset     string
	PauseUntil      *time.Time
	PauseReason     string
	Managed         bool // the user is in the state file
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

// UserPoolStatus summarizes one pool in GET /v1/kapi/status.
type UserPoolStatus struct {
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
	User      string               `json:"user"`
	Client    string               `json:"client"`
	Role      string               `json:"role"`
	Models    []string             `json:"models"`
	ModelInfo map[string]ModelInfo `json:"model_info,omitempty"`
	Budgets   []BudgetStatus       `json:"budgets,omitempty"`
	Pools     []UserPoolStatus     `json:"pools"`
}

// DiscoveredModel describes a model returned by an upstream /v1/models endpoint.
type DiscoveredModel struct {
	ID              string // the full name
	Kind            string
	ContextWindow   int
	MaxOutputTokens int
	Capabilities    config.ModelCapabilities
	LoadState       ModelLoadState
}

// QueuedRequestSnapshot captures one request waiting in the queue of a pool.
type QueuedRequestSnapshot struct {
	ID        uint64
	UserID    string
	UserName  string
	ClientID  string
	Model     string
	Pool      string
	QueuedAt  time.Time
	TimeoutAt time.Time
	Reason    WaitReason
	Blockers  []Blocker // for what it waits, only with WaitForMemory

	// GoesFirstAt is when the request goes before higher access levels. It is zero with WaitForExclusive, and when
	// the request reaches its timeout before.
	GoesFirstAt time.Time
}

// PoolSnapshot is the point-in-time state of one pool.
type PoolSnapshot struct {
	ID                    string
	Name                  string
	MaxConcurrentRequests int
	QueueTimeout          time.Duration
	TurnDuration          time.Duration
	CapacityOverridden    bool
	CountedActiveInFlight int
	TotalActiveInFlight   int
	StreamingRequests     int
	StreamedTokens        int64
	QueuedRequests        int
	AccessLevels          []AccessLevelStatus // users whose access is not normal, the highest level first
}

// Snapshot is a consistent point-in-time view used by both /metrics and the admin UI.
type Snapshot struct {
	Now                  time.Time
	Maintenance          bool
	MaintenanceReason    string
	Announcements        []AnnouncementSnapshot // the newest first
	Pools                []PoolSnapshot
	PoolUserAccess       map[string]map[string]PoolUserAccess // by pool and user
	Users                []UserSnapshot
	DiscoveredModels     []string
	ModelShortNames      map[string]string // by full name, only for models which a short name leads to
	StaleModels          []string
	ModelMemberEnabled   map[string]bool
	ModelMemberChangedAt map[string]time.Time
	ModelKinds           map[string]string
	ModelContextWindows  map[string]int
	ModelMaxOutputTokens map[string]int
	ModelCapabilities    map[string]config.ModelCapabilities
	UserModelAccess      []UserModelAccessRule
	ModelLastUsed        map[string]time.Time
	ActiveRequests       map[ActiveKey]int
	ActiveRequestList    []ActiveRequestSnapshot
	QueuedRequests       []QueuedRequestSnapshot
	ActiveSecondsTotal   map[ActiveKey]float64
	Upstreams            []UpstreamSnapshot
	UpstreamRuntime      map[string]UpstreamRuntime
	ModelRuntime         map[string]ModelRuntime
}

// Engine enforces all kapi access policies, persists runtime state, and tracks in-flight requests.
type Engine struct {
	settings

	changeMu       sync.Mutex // locked before mu
	onConfigChange func(before, after config.Config)

	mu        sync.Mutex
	base      config.Config // only what the config files contain
	stateFile string
	now       func() time.Time

	state               PersistedState
	lastRequestAt       map[poolUserKey]time.Time // when a user last had a request
	turns               map[string]*poolTurns
	modelSizes          map[string]int64
	memoryLimits        map[string]int64
	discoveredModels    []string          // sorted
	shortNames          map[string]string // by full name, only for models which a short name leads to
	modelKinds          map[string]string
	modelContextWindows map[string]int
	modelMaxOutput      map[string]int
	modelCapabilities   map[string]config.ModelCapabilities
	nextReqID           uint64
	active              map[uint64]*activeReq
	completedSeconds    map[ActiveKey]float64
	waiters             map[string][]*queueWaiter
	queuedBodyBytes     int64
	poolEWMA            map[string]*ewmaDuration

	userLastActive      map[string]time.Time
	userSessionReqs     map[string]int64
	userSessionToks     map[string]int64
	modelLastUsed       map[string]time.Time
	upstreamHealth      map[string]UpstreamHealth
	upstreamAnswered    map[string]bool // since the start
	upstreamRuntime     map[string]UpstreamRuntime
	budgetBuckets       map[string][]budgetBucket
	suppressedClientIDs map[string]bool // the keys which skipped users had at the start
	startupWarnings     []string
	runtimeKeyIndex     atomic.Pointer[map[[32]byte]RuntimeKeyIdentity]
}

// New creates a policy Engine from cfg, loading existing stateFile if present.
func New(cfg config.Config, stateFile string, now func() time.Time) (*Engine, error) {
	state, empty, err := loadState(stateFile)
	if err != nil {
		return nil, err
	}

	e := newEngine(cfg, state, stateFile, now)
	if empty {
		e.startupWarnings = append(
			e.startupWarnings,
			fmt.Sprintf("state file %s is empty, starting without runtime state", stateFile),
		)
	}

	return e, nil
}

// NewInMemory creates an engine which starts with the given state and never saves it.
func NewInMemory(cfg config.Config, state PersistedState, now func() time.Time) *Engine {
	state.Version = stateVersion

	return newEngine(cfg, state, "", now)
}

func newEngine(cfg config.Config, state PersistedState, stateFile string, now func() time.Time) *Engine {
	if now == nil {
		now = time.Now
	}

	e := &Engine{
		base:                cfg,
		stateFile:           stateFile,
		now:                 now,
		lastRequestAt:       make(map[poolUserKey]time.Time),
		turns:               make(map[string]*poolTurns),
		modelSizes:          make(map[string]int64),
		memoryLimits:        make(map[string]int64),
		active:              make(map[uint64]*activeReq),
		completedSeconds:    make(map[ActiveKey]float64),
		waiters:             make(map[string][]*queueWaiter),
		poolEWMA:            make(map[string]*ewmaDuration),
		userLastActive:      make(map[string]time.Time),
		userSessionReqs:     make(map[string]int64),
		userSessionToks:     make(map[string]int64),
		modelLastUsed:       make(map[string]time.Time),
		modelKinds:          make(map[string]string),
		modelContextWindows: make(map[string]int),
		upstreamHealth:      make(map[string]UpstreamHealth),
		upstreamAnswered:    make(map[string]bool),
		upstreamRuntime:     make(map[string]UpstreamRuntime),
		budgetBuckets:       make(map[string][]budgetBucket),
		state:               state.clone(),
	}

	e.settings = newSettings(cfg, &e.state)
	// The keys of a skipped user must not work for the user in the config file. New keys of that user do.
	e.suppressedClientIDs = make(map[string]bool)
	for cid, rc := range e.state.RuntimeClients {
		if e.collidedUsers[rc.User] {
			e.suppressedClientIDs[cid] = true
		}
	}
	poolWarnings := e.validatePoolCapacityOverridesLocked()
	e.state.UserModelAccess = normalizeUserModelAccess(e.state.UserModelAccess)
	clientWarnings := e.reconcileRuntimeClients()
	levelWarnings := e.reconcileAccessLevels()
	e.startupWarnings = slices.Concat(e.warnings(), poolWarnings, clientWarnings, levelWarnings)

	return e
}

func (e *Engine) poolNameLocked(gid string) string {
	if g, ok := e.poolMap[gid]; ok && g.Name != "" {
		return g.Name
	}

	return gid
}

func (e *Engine) poolTargetLabelLocked(gid string) string {
	if len(e.pools) == 1 {
		return "The pool"
	}

	return "Pool " + e.poolNameLocked(gid)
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
		return cmp.Or(strings.Compare(a.User, b.User), strings.Compare(a.Model, b.Model))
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

func loadState(stateFile string) (PersistedState, bool, error) {
	empty := PersistedState{Version: stateVersion}
	if stateFile == "" {
		return empty, false, nil
	}
	raw, err := os.ReadFile(stateFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return empty, false, nil
		}

		return empty, false, fmt.Errorf("read state file: %w", err)
	}

	if len(bytes.TrimSpace(raw)) == 0 {
		return empty, true, nil
	}

	var st PersistedState
	if err := yaml.Unmarshal(raw, &st); err != nil {
		return empty, false, fmt.Errorf("parse state file: %w", err)
	}
	if st.Version != stateVersion {
		return empty, false, fmt.Errorf(
			"state file %s has version %d instead of %d: remove the keys group_capacity_overrides, access_levels, "+
				"model_member_enabled, model_member_changed_at and user_model_access, and add \"version: %d\"",
			stateFile, st.Version, stateVersion, stateVersion,
		)
	}

	return st, false, nil
}

func (e *Engine) saveStateLocked() error { return e.saveState(&e.state) }

func (e *Engine) saveState(st *PersistedState) error {
	if e.stateFile == "" {
		return nil
	}

	data, err := yaml.Marshal(st)
	if err != nil {
		return fmt.Errorf("marshal state: %w", err)
	}

	dir := filepath.Dir(e.stateFile)
	if err = os.MkdirAll(dir, 0o750); err != nil {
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

	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)

		return fmt.Errorf("sync temp state: %w", err)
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

	maps.DeleteFunc(e.state.Announcements, func(_ string, a Announcement) bool { return a.hasEnded(now) })

	e.pruneBudgetResetsLocked(now)
}

func (e *Engine) isModelEnabledForMemberLocked(model string) bool {
	if enabled, ok := e.state.ModelMemberEnabled[model]; ok {
		return enabled
	}

	return e.memberDefault(model)
}

// memberDefault reports whether members can use a model about which no admin has decided. The models of an upstream
// which does not exist anymore are turned off, because their names can still be in the history.
func (s *settings) memberDefault(model string) bool {
	upstreamID, _ := config.SplitModelID(model)
	uc, ok := s.cfg.Upstreams[upstreamID]

	return ok && cmp.Or(uc.DefaultMemberAccess, s.cfg.Policy.DefaultMemberAccess) == config.MemberAccessAllow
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

func (e *Engine) totalActiveInPoolLocked(poolID string) int {
	n := 0
	for _, req := range e.active {
		if req.poolID == poolID {
			n++
		}
	}

	return n
}

func (e *Engine) countedActiveInPoolLocked(poolID string) int {
	n := 0
	for _, req := range e.active {
		if !req.exemptConcurrency && req.poolID == poolID {
			n++
		}
	}

	return n
}

func (e *Engine) validatePoolCapacityOverridesLocked() []string {
	var warnings []string
	for gid, ov := range e.state.PoolCapacityOverrides {
		cfgPool, ok := e.poolMap[gid]
		if !ok {
			delete(e.state.PoolCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for unknown pool %q", gid))

			continue
		}

		parsedTimeout := cfgPool.QueueTimeout
		if raw := strings.TrimSpace(ov.QueueTimeout); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil {
				delete(e.state.PoolCapacityOverrides, gid)
				warnings = append(
					warnings,
					fmt.Sprintf(
						"ignoring state.yaml capacity override for pool %q: invalid queue_timeout %q",
						gid,
						ov.QueueTimeout,
					),
				)

				continue
			}
			parsedTimeout = d
		}

		if err := validatePoolCapacity(ov.MaxConcurrentRequests, parsedTimeout); err != nil {
			delete(e.state.PoolCapacityOverrides, gid)
			warnings = append(warnings, fmt.Sprintf("ignoring state.yaml capacity override for pool %q: %v", gid, err))

			continue
		}

		if ov.MaxConcurrentRequests == cfgPool.MaxConcurrentRequests &&
			parsedTimeout == cfgPool.QueueTimeout {
			delete(e.state.PoolCapacityOverrides, gid)

			continue
		}
		warnings = append(warnings, fmt.Sprintf(
			"state.yaml capacity override is active for pool %q (max_concurrent=%d, queue_timeout=%s)",
			gid,
			ov.MaxConcurrentRequests,
			parsedTimeout,
		))
	}

	return warnings
}

func validatePoolCapacity(maxConc int, queueTimeout time.Duration) error {
	if maxConc < 0 {
		return fmt.Errorf("%w: max_concurrent_requests must be >= 0", ErrInvalidCapacity)
	}
	if queueTimeout < 0 {
		return fmt.Errorf("%w: queue_timeout must be >= 0", ErrInvalidCapacity)
	}

	return nil
}

func (e *Engine) effectivePoolLocked(poolID string) (config.NamedPool, bool) {
	g, ok := e.poolMap[poolID]
	if !ok {
		return config.NamedPool{}, false
	}
	if ov, hasOv := e.state.PoolCapacityOverrides[poolID]; hasOv {
		g.MaxConcurrentRequests = ov.MaxConcurrentRequests
		if d, err := time.ParseDuration(strings.TrimSpace(ov.QueueTimeout)); err == nil && d >= 0 {
			g.QueueTimeout = d
		}
	}

	return g, true
}

func (e *Engine) poolMaxConcurrentLocked(poolID string) int {
	if g, ok := e.effectivePoolLocked(poolID); ok {
		return g.MaxConcurrentRequests
	}

	return 0
}

// ModelMetadata is what is known about a model on one upstream. The config goes before what the upstream reports.
type ModelMetadata struct {
	Kind            string // empty when unknown
	ContextWindow   int    // 0 when unknown
	MaxOutputTokens int    // 0 when unknown
	Capabilities    config.ModelCapabilities
}

// Now returns the engine's current clock time.
func (e *Engine) Now() time.Time {
	return e.now()
}

// UserInfo holds basic identity and client metadata for one user without building a full Snapshot.
type UserInfo struct {
	ID       string
	Name     string
	Role     config.Role
	ClientID string // preferred client ID (trusted client if present, otherwise first sorted client)
}

// UserInfo returns basic metadata for userID without allocating a full Snapshot.
func (e *Engine) UserInfo(userID string) (UserInfo, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()

	u, ok := e.cfg.Users[userID]
	if !ok {
		return UserInfo{}, false
	}

	trusted := config.TrustedClientID(userID)
	var clientID string
	for cid, cl := range e.cfg.Clients {
		if cl.User != userID {
			continue
		}
		if cid == trusted {
			clientID = cid

			break
		}
		if clientID == "" || cid < clientID {
			clientID = cid
		}
	}
	if clientID != trusted {
		for cid, rc := range e.state.RuntimeClients {
			if rc.User != userID || e.suppressedClientIDs[cid] {
				continue
			}
			if clientID == "" || cid < clientID {
				clientID = cid
			}
		}
	}

	return UserInfo{
		ID:       userID,
		Name:     u.Name,
		Role:     u.Role,
		ClientID: clientID,
	}, true
}

// VisibleModel holds everything GET /v1/models needs for one model visible to a caller,
// resolved under a single engine lock acquisition.
type VisibleModel struct {
	ID        string
	Name      string
	Meta      ModelMetadata
	KindIsSet bool
}

// VisibleModels resolves the models from discovered that userID may access, along with their
// effective metadata and client-facing names, under a single lock acquisition.
func (e *Engine) VisibleModels(userID string, discovered []DiscoveredModel) []VisibleModel {
	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.cfg.Users[userID]; !ok {
		return nil
	}

	out := make([]VisibleModel, 0, len(discovered))
	for _, dm := range discovered {
		if !e.isModelAllowedForUserLocked(userID, dm.ID) {
			continue
		}

		out = append(out, VisibleModel{
			ID:        dm.ID,
			Name:      e.modelNameLocked(dm.ID),
			Meta:      e.modelMetadataLocked(dm),
			KindIsSet: e.cfg.Models[dm.ID].Kind != "",
		})
	}

	return out
}

// ModelMetadata returns the metadata of a discovered model.
func (e *Engine) ModelMetadata(dm DiscoveredModel) ModelMetadata {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.modelMetadataLocked(dm)
}

func (e *Engine) modelMetadataLocked(dm DiscoveredModel) ModelMetadata {
	var polled ModelRuntime
	upstreamID, _ := config.SplitModelID(dm.ID)
	if rt, ok := e.upstreamRuntime[upstreamID]; ok && rt.Error == "" {
		polled = rt.Models[dm.ID]
	}

	mc := e.cfg.Models[dm.ID]
	meta := ModelMetadata{
		Kind: cmp.Or(
			strings.TrimSpace(mc.Kind),
			config.NormalizeModelKind(dm.Kind),
			polled.Kind,
			e.upstreamDefaultKinds[upstreamID],
		),
		ContextWindow:   cmp.Or(dm.ContextWindow, polled.ContextWindow),
		MaxOutputTokens: dm.MaxOutputTokens,
		Capabilities:    mc.Capabilities.MergeDefaults(dm.Capabilities).MergeDefaults(polled.Capabilities),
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

// poolOf returns the pool of a model.
func (e *Engine) poolOf(model string) string {
	upstreamID, _ := config.SplitModelID(model)

	return e.upstreamPools[upstreamID]
}

// checkPolicyLocked returns the denial of a request which must not start and must not wait either.
func (e *Engine) checkPolicyLocked(poolID string, w *queueWaiter, now time.Time) (Decision, bool) {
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

	// An admin can remove an upstream, its model or move it to another pool while the request waits.
	currentPool := e.poolOf(w.model)
	if !e.offersModel(w.model) {
		currentPool = ""
	}
	switch currentPool {
	case "":
		return Decision{
			HTTPStatus: http.StatusNotFound,
			Reason:     ReasonModelNotFound,
			Message:    ModelNotFoundMessage(w.model),
		}, true
	case poolID:
	default:
		return e.busyDecisionLocked(poolID, WaitForSlot, now), true
	}

	// Maintenance stops all new requests while the running ones finish.
	if e.state.Maintenance {
		return e.maintenanceDeniedDecisionLocked(), true
	}

	// A request waits for the end of the exclusive access only when that is within its queue timeout.
	if holder, endsAt, excluded := e.exclusiveOfOtherLocked(poolID, w.userID); excluded &&
		(!w.canWait || endsAt.After(w.timeoutAt)) {
		label := e.poolTargetLabelLocked(poolID)
		until := e.state.AccessLevels[poolID][holder].Until.UTC().Format(time.RFC3339)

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
			AvailableAt: e.earliestAvailableInPoolLocked(poolID, w.userID, now),
			NoRetry:     true,
		}, true
	}

	if blocked, until := e.isUserBlockedLocked(w.userID, now); blocked {
		return Decision{
			HTTPStatus:  http.StatusServiceUnavailable,
			Reason:      "paused",
			Message:     formatBlockedDenied(until, e.state.UserPauses[w.userID].Reason),
			AvailableAt: e.earliestAvailableInPoolLocked(poolID, w.userID, now),
		}, true
	}

	// LookupModel has checked this already, but the access can change while the request waits.
	if !e.isModelAllowedForUserLocked(w.userID, w.model) {
		return Decision{
			HTTPStatus:   http.StatusNotFound,
			Reason:       ReasonModelNotFound,
			Message:      ModelNotFoundMessage(w.model),
			AdminMessage: fmt.Sprintf("%v: %q", ErrModelNotAllowed, w.model),
		}, true
	}
	for _, other := range w.opts.OtherModels {
		offered := e.offersModel(other.ID)
		if !offered || !e.isModelAllowedForUserLocked(w.userID, other.ID) {
			sent := cmp.Or(other.Sent, other.ID)
			adminMsg := fmt.Sprintf("%v: %q", ErrModelNotAllowed, other.ID)
			if !offered {
				adminMsg = ModelNotFoundMessage(other.ID)
			}

			return Decision{
				HTTPStatus:   http.StatusNotFound,
				Reason:       ReasonModelNotFound,
				Message:      ModelNotFoundMessage(sent),
				AdminMessage: adminMsg,
				DeniedModel:  sent,
			}, true
		}
	}

	return e.budgetDenialLocked(w.userID, now)
}

func (e *Engine) startLocked(poolID string, w *queueWaiter, now time.Time) (Decision, *Lease) {
	_, metricsClientID, _ := e.clientLocked(w.clientID)
	req := &activeReq{
		id:                w.id,
		userID:            w.userID,
		clientID:          w.clientID,
		metricsClientID:   metricsClientID,
		model:             w.model,
		poolID:            poolID,
		startedAt:         now,
		userName:          w.userName,
		cancel:            w.cancel,
		exemptConcurrency: w.opts.ExemptConcurrency,
		runAlone:          w.runAlone,
	}
	e.active[w.id] = req

	dec := Decision{Allowed: true}
	if !w.opts.ExemptConcurrency {
		e.poolTurnsLocked(poolID).recordStart(w.userID, now)
		if maxConc := e.poolMaxConcurrentLocked(poolID); maxConc > 0 {
			dec.ConcurrencyLimit = maxConc
			dec.ConcurrencyAvailable = max(maxConc-e.countedActiveInPoolLocked(poolID), 0)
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
	e.lastRequestAt[poolUserKey{pool: req.poolID, user: req.userID}] = now

	if !served {
		return
	}
	t := e.poolTurnsLocked(req.poolID)
	t.recentModels[userModel{user: req.userID, model: req.model}] = now
	if !req.exemptConcurrency {
		t.recentSlots[req.userID] = now
		e.recordPoolDurationLocked(req.poolID, elapsed.Seconds())
	}
}

func (e *Engine) isDiscoveredLocked(model string) bool {
	_, found := slices.BinarySearch(e.discoveredModels, model)

	return found
}

// ValidatePool returns nil if poolID is empty or matches a configured pool,
// and ErrPoolNotFound otherwise.
func (e *Engine) ValidatePool(poolID string) error {
	gid := strings.ToLower(strings.TrimSpace(poolID))
	if gid == "" {
		return nil
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if _, ok := e.poolMap[gid]; !ok {
		return fmt.Errorf("%w %q", ErrPoolNotFound, gid)
	}

	return nil
}

// CancelRunningRequests cancels running requests in all pools and returns how many were canceled.
func (e *Engine) CancelRunningRequests() int {
	return e.CancelRunningRequestsInPool("")
}

// CancelRunningRequestsInPool cancels the running requests in poolID (or in all pools when poolID is empty) and
// returns how many were canceled. Waiting requests stay in the queue. Except during maintenance, the requests of
// users above normal access keep running, or only those of the User with exclusive access if there is one.
func (e *Engine) CancelRunningRequestsInPool(poolID string) int {
	e.mu.Lock()
	e.expireLocked(e.now())
	gid := strings.ToLower(strings.TrimSpace(poolID))

	cancels := make([]context.CancelFunc, 0, len(e.active))
	for _, req := range e.active {
		if (gid != "" && req.poolID != gid) || req.cancel == nil {
			continue
		}
		if !e.state.Maintenance && e.userLevelLocked(req.poolID, req.userID).aboveNormal() {
			if _, _, excluded := e.exclusiveOfOtherLocked(req.poolID, req.userID); !excluded {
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
			w.ch <- admitResult{dec: RequestCanceled(ownerUserID)}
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

// RecordUpstreamHealth stores the result of the latest /v1/models check of an upstream.
func (e *Engine) RecordUpstreamHealth(upstreamID string, healthy bool, modelCount int, errMsg string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.upstreamHealth[upstreamID] = UpstreamHealth{
		Healthy:    healthy,
		LastCheck:  e.now(),
		LastError:  errMsg,
		ModelCount: modelCount,
	}
	if healthy {
		e.upstreamAnswered[upstreamID] = true
	}
}

func (e *Engine) dispatchAllLocked() {
	now := e.now()
	for _, g := range e.pools {
		e.dispatchLocked(g.ID, now)
	}
	for poolID := range maps.Clone(e.waiters) {
		if !hasKey(e.poolMap, poolID) {
			e.dispatchLocked(poolID, now) // denies all, because the pool does not exist anymore
		}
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

// SetPoolCapacity persists runtime concurrency and queue overrides for poolID. When the pool is in the state file, it
// changes the pool itself.
// A zero queueTimeout turns the queue off, and nil keeps the current one.
// When the requested values match the configured defaults, the override entry is removed.
// After persistence succeeds, parked waiters in the pool are immediately dispatched.
func (e *Engine) SetPoolCapacity(poolID string, maxConc int, newTimeout *time.Duration) error {
	gid := strings.ToLower(strings.TrimSpace(poolID))

	return e.change(func(st *PersistedState) error {
		cfgPool, ok := e.poolMap[gid]
		if !ok {
			return fmt.Errorf("%w %q", ErrPoolNotFound, gid)
		}

		current, _ := e.effectivePoolLocked(gid)
		queueTimeout := current.QueueTimeout
		if newTimeout != nil {
			queueTimeout = *newTimeout
		}
		if err := validatePoolCapacity(maxConc, queueTimeout); err != nil {
			return err
		}

		delete(st.PoolCapacityOverrides, gid)
		if !hasKey(e.base.Pools, gid) {
			pc := st.Pools[gid]
			pc.MaxConcurrentRequests = maxConc
			if newTimeout != nil {
				pc.QueueTimeout = newTimeout
			}
			st.Pools[gid] = pc.WithoutDefaults()

			return nil
		}
		if maxConc == cfgPool.MaxConcurrentRequests && queueTimeout == cfgPool.QueueTimeout {
			return nil
		}
		ov := PoolCapacityOverride{MaxConcurrentRequests: maxConc}
		if queueTimeout != cfgPool.QueueTimeout { // otherwise a later change in the config applies
			ov.QueueTimeout = queueTimeout.String()
		}
		st.PoolCapacityOverrides[gid] = ov

		return nil
	})
}

// ResetPoolCapacity removes any runtime capacity override for poolID so configured limits apply again.
// It is idempotent for known pools and returns ErrPoolNotFound for unknown pools.
func (e *Engine) ResetPoolCapacity(poolID string) error {
	gid := strings.ToLower(strings.TrimSpace(poolID))

	return e.change(func(st *PersistedState) error {
		if !hasKey(e.poolMap, gid) {
			return fmt.Errorf("%w %q", ErrPoolNotFound, gid)
		}
		delete(st.PoolCapacityOverrides, gid)

		return nil
	})
}

// Errors returned by Engine methods, so callers can tell the reasons apart.
var (
	// ErrUnknownUser is returned when a User ID is not configured.
	ErrUnknownUser = errors.New("unknown user")
	// ErrUnknownBudget is returned when a budget ID is not configured.
	ErrUnknownBudget = errors.New("unknown budget")
	// ErrPoolNotFound is returned when a mutation targets an unknown pool ID.
	ErrPoolNotFound = errors.New("unknown pool")
	// ErrInvalidCapacity is returned when a pool capacity or queue override is invalid.
	ErrInvalidCapacity = errors.New("invalid pool capacity")
	// ErrUnknownModel is returned when pruning a Model that is not stored.
	ErrUnknownModel = errors.New("unknown model")
	// ErrModelInUse is returned when pruning a Model that the Upstream still advertises.
	ErrModelInUse = errors.New("model is currently active upstream")
	// ErrCallerPaused is returned when a paused user attempts to create a portal API key.
	ErrCallerPaused = errors.New("caller is paused")
	// ErrUnknownClient is returned when a mutation targets a Client that does not exist.
	ErrUnknownClient = errors.New("unknown client")
)

// poolsForUserLocked returns the pools in which a User can use a model.
func (e *Engine) poolsForUserLocked(uid string) []config.NamedPool {
	if e.cfg.Users[uid].Role == config.RoleAdmin {
		return e.pools
	}
	used := make(map[string]bool, len(e.pools))
	for _, m := range e.discoveredModels {
		if e.isModelAllowedForUserLocked(uid, m) {
			used[e.poolOf(m)] = true
		}
	}

	return slices.DeleteFunc(slices.Clone(e.pools), func(p config.NamedPool) bool { return !used[p.ID] })
}

// ModelAccessChecker returns a thread-safe snapshot predicate that evaluates whether userID
// may access any model ID, including historical models which an upstream still offers but no longer advertises.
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
	current := e.settings
	overrides := make(map[string]ModelAccess)
	for _, rule := range e.state.UserModelAccess {
		if rule.User == userID {
			overrides[rule.Model] = rule.Access
		}
	}

	return func(model string) bool {
		if !current.offersModel(model) {
			return false
		}
		if access, hasOverride := overrides[model]; hasOverride {
			return access == ModelAccessAllow
		}
		if enabled, hasEntry := memberEnabled[model]; hasEntry {
			return enabled
		}

		return current.memberDefault(model)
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
	if !e.isDiscoveredLocked(model) {
		return fmt.Errorf("%w %q", ErrUnknownModel, model)
	}

	prev, existed := e.state.ModelMemberEnabled[model]
	wasEnabled := e.isModelEnabledForMemberLocked(model)
	prevChangedAt, hadChangedAt := e.state.ModelMemberChangedAt[model]
	prevRules := slices.Clone(e.state.UserModelAccess)
	e.state.ModelMemberEnabled[model] = enabled
	if wasEnabled != enabled {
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
		if e.isModelEnabledForMemberLocked(m) != enabled {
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

		if !e.isDiscoveredLocked(model) && !slices.Contains(e.savedModelsLocked(), model) {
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
	if model == "" {
		return errors.New("model must not be empty")
	}

	return e.change(func(st *PersistedState) error {
		if e.isDiscoveredLocked(model) {
			return fmt.Errorf("%w: %q", ErrModelInUse, model)
		}

		if !slices.Contains(e.savedModelsLocked(), model) {
			return fmt.Errorf("%w %q", ErrUnknownModel, model)
		}

		delete(st.ModelMemberEnabled, model)
		delete(st.ModelMemberChangedAt, model)
		delete(st.Models, model)
		st.UserModelAccess = slices.DeleteFunc(st.UserModelAccess, func(r UserModelAccessRule) bool {
			return r.Model == model
		})

		return nil
	})
}

// UpdateDiscoveredModels replaces the models which the upstreams offer.
func (e *Engine) UpdateDiscoveredModels(models []string) {
	meta := make([]DiscoveredModel, 0, len(models))
	for _, id := range models {
		meta = append(meta, DiscoveredModel{ID: id})
	}

	e.UpdateDiscoveredModelsWithMeta(meta)
}

// UpdateDiscoveredModelsWithMeta replaces the discovered models and what the upstreams report about them.
func (e *Engine) UpdateDiscoveredModelsWithMeta(models []DiscoveredModel) {
	e.mu.Lock()
	defer e.mu.Unlock()

	seen := make(map[string]struct{}, len(models))
	out := make([]string, 0, len(models))
	kinds := make(map[string]string, len(models))
	contextWindows := make(map[string]int, len(models))
	maxOutput := make(map[string]int)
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

		if dm.ContextWindow > 0 {
			contextWindows[id] = dm.ContextWindow
		}

		if dm.MaxOutputTokens > 0 {
			maxOutput[id] = dm.MaxOutputTokens
		}

		if dm.Capabilities.HasAny() {
			capabilities[id] = dm.Capabilities
		}
	}

	slices.Sort(out)
	e.discoveredModels = out
	e.updateShortNamesLocked()
	e.modelKinds = kinds
	e.modelContextWindows = contextWindows
	e.modelMaxOutput = maxOutput
	e.modelCapabilities = capabilities

	if e.state.ModelMemberEnabled == nil {
		e.state.ModelMemberEnabled = make(map[string]bool)
	}

	if e.state.ModelMemberChangedAt == nil {
		e.state.ModelMemberChangedAt = make(map[string]time.Time)
	}
}

// IsModelAllowedForUser reports whether a model should be visible in GET /v1/models for userID.
func (e *Engine) IsModelAllowedForUser(userID, model string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.isModelAllowedForUserLocked(userID, model)
}

func (e *Engine) earliestAvailableInPoolLocked(poolID, userID string, now time.Time) int64 {
	if e.state.Maintenance {
		return -1
	}

	var maxUntil int64

	if holder, _, excluded := e.exclusiveOfOtherLocked(poolID, userID); excluded {
		maxUntil = e.state.AccessLevels[poolID][holder].Until.Unix()
	}

	if blocked, until := e.isUserBlockedLocked(userID, now); blocked {
		if until == nil {
			return -1
		}

		maxUntil = max(maxUntil, until.Unix())
	}

	return maxUntil
}

// Snapshot returns a consistent point-in-time view of all policy and activity state.
func (e *Engine) Snapshot() Snapshot {
	return e.snapshot(true)
}

// MetricsSnapshot returns a point-in-time view for Prometheus scraping, skipping budget release curves
// and exhaustion forecasts that metrics do not export.
func (e *Engine) MetricsSnapshot() Snapshot {
	return e.snapshot(false)
}

func (e *Engine) snapshot(includeBudgetDetails bool) Snapshot {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	snap := Snapshot{
		Now:                  now,
		Announcements:        e.announcementsLocked(),
		DiscoveredModels:     slices.Clone(e.discoveredModels),
		ModelShortNames:      maps.Clone(e.shortNames),
		StaleModels:          e.staleModelsLocked(),
		ModelMemberEnabled:   make(map[string]bool, len(e.discoveredModels)),
		ModelMemberChangedAt: maps.Clone(e.state.ModelMemberChangedAt),
		ModelKinds:           maps.Clone(e.modelKinds),
		ModelContextWindows:  maps.Clone(e.modelContextWindows),
		ModelMaxOutputTokens: maps.Clone(e.modelMaxOutput),
		ModelCapabilities:    maps.Clone(e.modelCapabilities),
		UserModelAccess:      slices.Clone(e.state.UserModelAccess),
		ModelLastUsed:        maps.Clone(e.modelLastUsed),
		ActiveRequests:       make(map[ActiveKey]int),
		ActiveSecondsTotal:   make(map[ActiveKey]float64, len(e.completedSeconds)+len(e.active)),
	}

	for _, m := range e.discoveredModels {
		snap.ModelMemberEnabled[m] = e.isModelEnabledForMemberLocked(m)
	}

	maps.Copy(snap.ActiveSecondsTotal, e.completedSeconds)
	activeByUser := e.populateActiveLocked(&snap, now)
	e.populatePoolsLocked(&snap)
	e.populateUsersLocked(&snap, activeByUser, now, includeBudgetDetails)
	e.populateUpstreamsLocked(&snap)
	e.populateRuntimeLocked(&snap)
	if len(e.upstreamDefaultKinds) > 0 {
		for _, m := range snap.DiscoveredModels {
			if snap.ModelKinds[m] != "" {
				continue
			}
			upstreamID, _ := config.SplitModelID(m)
			if dk := e.upstreamDefaultKinds[upstreamID]; dk != "" {
				if snap.ModelKinds == nil {
					snap.ModelKinds = make(map[string]string)
				}
				snap.ModelKinds[m] = dk
			}
		}
	}

	return snap
}

func (e *Engine) populateUpstreamsLocked(snap *Snapshot) {
	snap.Upstreams = make([]UpstreamSnapshot, 0, len(e.upstreams))
	for _, nu := range e.upstreams {
		snap.Upstreams = append(snap.Upstreams, UpstreamSnapshot{
			UpstreamHealth: e.upstreamHealth[nu.ID],
			ID:             nu.ID,
			Name:           nu.Config.Name,
			Type:           nu.Config.Type,
			URL:            nu.Config.URL,
			Pool:           nu.Config.Pool,
		})
	}
}

// staleModelsLocked returns the saved models which no upstream offers anymore. A model of an upstream which has
// not answered since the start is not one of them.
func (e *Engine) staleModelsLocked() []string {
	discovered := make(map[string]struct{}, len(e.discoveredModels))
	for _, m := range e.discoveredModels {
		discovered[m] = struct{}{}
	}

	var stale []string
	for _, m := range e.savedModelsLocked() {
		upstreamID, _ := config.SplitModelID(m)
		if _, configured := e.upstreamPools[upstreamID]; configured && !e.upstreamAnswered[upstreamID] {
			continue
		}
		if _, ok := discovered[m]; !ok {
			stale = append(stale, m)
		}
	}

	return stale
}

// savedModelsLocked returns the models about which the state file has something.
func (e *Engine) savedModelsLocked() []string {
	models := slices.Concat(
		slices.Collect(maps.Keys(e.state.ModelMemberEnabled)), slices.Collect(maps.Keys(e.state.Models)),
	)
	for _, r := range e.state.UserModelAccess {
		models = append(models, r.Model)
	}
	slices.Sort(models)

	return slices.Compact(models)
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
		reqList = append(reqList, ActiveRequestSnapshot{
			ID:             req.id,
			UserID:         req.userID,
			UserName:       req.userName,
			ClientID:       req.clientID,
			Model:          req.model,
			Pool:           req.poolID,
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
				Pool:      gid,
				QueuedAt:  w.queuedAt,
				TimeoutAt: w.timeoutAt,
				Reason:    w.reason,
				Blockers:  slices.Clone(w.blockers),

				GoesFirstAt: w.goesFirstAt,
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

func (e *Engine) buildPoolSnapshotLocked(g config.NamedPool) PoolSnapshot {
	eff, ok := e.effectivePoolLocked(g.ID)
	if !ok {
		eff = g
	}
	_, overridden := e.state.PoolCapacityOverrides[g.ID]

	gs := PoolSnapshot{
		ID:                    eff.ID,
		Name:                  eff.Name,
		MaxConcurrentRequests: eff.MaxConcurrentRequests,
		QueueTimeout:          eff.QueueTimeout,
		TurnDuration:          eff.TurnDuration,
		CapacityOverridden:    overridden,
		CountedActiveInFlight: e.countedActiveInPoolLocked(eff.ID),
		TotalActiveInFlight:   e.totalActiveInPoolLocked(eff.ID),
		QueuedRequests:        len(e.waiters[eff.ID]),
	}

	for _, req := range e.active {
		if streamed := req.streamedTokens.Load(); req.poolID == g.ID &&
			(streamed > 0 || req.firstTokenUnixNs.Load() > 0) {
			gs.StreamingRequests++
			gs.StreamedTokens += streamed
		}
	}
	gs.AccessLevels = e.accessLevelStatusesLocked(g.ID)

	return gs
}

func (e *Engine) populatePoolsLocked(snap *Snapshot) {
	snap.Maintenance = e.state.Maintenance
	snap.MaintenanceReason = e.state.MaintenanceReason

	snap.Pools = make([]PoolSnapshot, 0, len(e.pools))
	for _, g := range e.pools {
		snap.Pools = append(snap.Pools, e.buildPoolSnapshotLocked(g))
	}
}

func (e *Engine) populateUsersLocked(
	snap *Snapshot,
	activeByUser map[string]map[string]struct{},
	now time.Time,
	includeBudgetDetails bool,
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

	snap.PoolUserAccess = make(map[string]map[string]PoolUserAccess, len(e.pools))
	for _, g := range e.pools {
		m := make(map[string]PoolUserAccess, len(e.cfg.Users))
		for uid := range e.cfg.Users {
			m[uid] = PoolUserAccess{
				State:       e.userAccessStateInPoolLocked(g.ID, uid, now),
				AvailableAt: e.earliestAvailableInPoolLocked(g.ID, uid, now),
			}
		}
		snap.PoolUserAccess[g.ID] = m
	}

	for _, uid := range e.cfg.SortedUserIDs() {
		u := e.cfg.Users[uid]
		p := e.state.UserPauses[uid]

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
			PausePreset:     pausePreset,
			PauseUntil:      pauseUntil,
			PauseReason:     pauseReason,
			Managed:         e.managedUsers[uid],
			ActiveModels:    models,
			Clients:         clientsByUser[uid],
			LastActive:      e.userLastActive[uid],
			SessionRequests: e.userSessionReqs[uid],
			SessionTokens:   e.userSessionToks[uid],
			Budgets:         e.userBudgetStatusesLocked(uid, now, includeBudgetDetails),
		})
	}
}

func (e *Engine) userAccessStateInPoolLocked(poolID, uid string, now time.Time) AccessState {
	if _, _, excluded := e.exclusiveOfOtherLocked(poolID, uid); excluded {
		return AccessDeniedExclusive
	}

	if blocked, until := e.isUserBlockedLocked(uid, now); blocked {
		if until != nil {
			return AccessDeniedBlocked
		}

		return AccessDeniedBlockedIndef
	}

	switch e.userLevelLocked(poolID, uid) {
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
		sc.URL = config.RedactURLKeepQuery(sc.URL)
		mi.Scores = &sc
	}

	return mi, true
}

// StatusForUser returns the allowed models of the caller, and the availability of each pool.
func (e *Engine) StatusForUser(userID, clientID string) UserStatus {
	e.mu.Lock()
	defer e.mu.Unlock()

	now := e.now()
	e.expireLocked(now)

	u := e.cfg.Users[userID]

	models := make([]string, 0, len(e.discoveredModels))
	var modelInfo map[string]ModelInfo
	for _, m := range e.discoveredModels {
		if !e.isModelAllowedForUserLocked(userID, m) {
			continue
		}

		name := e.modelNameLocked(m)
		models = append(models, name)
		if mi, ok := buildModelInfo(e.cfg.Models[m]); ok {
			if modelInfo == nil {
				modelInfo = make(map[string]ModelInfo)
			}

			modelInfo[name] = mi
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
	for _, g := range e.poolsForUserLocked(userID) {
		out.Pools = append(out.Pools, e.buildUserPoolStatusLocked(g, userID, now))
	}

	return out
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

func (e *Engine) buildUserPoolStatusLocked(g config.NamedPool, userID string, now time.Time) UserPoolStatus {
	gs := e.buildPoolSnapshotLocked(g)
	ugs := UserPoolStatus{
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

	gAccess := e.userAccessStateInPoolLocked(g.ID, userID, now)
	gAvailUnix := e.earliestAvailableInPoolLocked(g.ID, userID, now)
	isAdmin := e.cfg.Users[userID].Role == config.RoleAdmin
	applyUserPoolAccess(&ugs, gs, gAccess, e.state.UserPauses[userID], isAdmin)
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

func applyUserPoolAccess(ugs *UserPoolStatus, gs PoolSnapshot, access AccessState, pause *UserPause, isAdmin bool) {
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
		return fmt.Sprintf("kapi is in maintenance mode (%s)", reason)
	}

	return "kapi is in maintenance mode"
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
