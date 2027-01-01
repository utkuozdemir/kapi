package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
)

var (
	// ErrConfigOwned is returned when an object cannot be changed because it is in a config file.
	ErrConfigOwned = errors.New("is in the config file and can only be changed there")
	// ErrExists is returned when the ID of a new object is already in use.
	ErrExists = errors.New("already exists")
	// ErrInvalidSetting is returned when an object would not work with the new values.
	ErrInvalidSetting = errors.New("invalid setting")
	// ErrUnknownUpstream is returned when an upstream does not exist.
	ErrUnknownUpstream = errors.New("unknown upstream")
)

// object identifies an entry of the state file, for messages.
type object struct {
	kind string
	id   string
}

// settings is what applies now: the objects of the config files and of the state file. An object of the config files
// goes before one with the same ID in the state file (ADR 0019). It is replaced as a whole and never changed, so
// callers can keep using its maps without a lock.
type settings struct {
	cfg                  config.Config // its clients include those for the sign-in identities
	pools                []config.NamedPool
	poolMap              map[string]config.NamedPool
	upstreams            []config.NamedUpstream
	upstreamPools        map[string]string
	upstreamDefaultKinds map[string]string
	budgetDefs           []budgetDef
	managedUsers         map[string]bool   // the users from the state file
	collidedUsers        map[string]bool   // skipped users whose ID can belong to somebody else in the config files
	skipped              map[object]string // objects of the state file which have no effect, with the reason
}

// newSettings puts the objects of the state file beside those of the config files.
func newSettings(base config.Config, st *PersistedState) settings {
	s := settings{
		cfg:                  base,
		managedUsers:         make(map[string]bool),
		collidedUsers:        make(map[string]bool),
		skipped:              make(map[object]string),
		poolMap:              make(map[string]config.NamedPool),
		upstreamPools:        make(map[string]string),
		upstreamDefaultKinds: make(map[string]string),
	}
	s.cfg.Upstreams = cloneMap(base.Upstreams)
	s.cfg.Pools = cloneMap(base.Pools)
	s.cfg.Models = cloneMap(base.Models)
	s.cfg.Policy.Budgets = cloneMap(base.Policy.Budgets)
	s.cfg.Users = cloneMap(base.Users)
	s.cfg.Clients = cloneMap(base.Clients)

	s.addUpstreams(st)
	s.addPools(st)
	s.addBudgetsAndModels(st)
	for uid, u := range s.cfg.Users {
		if u.Identity != "" {
			s.cfg.Clients[config.TrustedClientID(uid)] = config.ClientConfig{User: uid}
		}
	}
	s.addUsers(st)

	s.pools = s.cfg.ResolvedPools()
	for _, p := range s.pools {
		s.poolMap[p.ID] = p
	}
	s.upstreams = s.cfg.ResolvedUpstreams()
	for _, nu := range s.upstreams {
		s.upstreamPools[nu.ID] = nu.Config.Pool
		if k := config.NormalizeModelKind(nu.Config.DefaultModelKind); k != "" {
			s.upstreamDefaultKinds[nu.ID] = k
		}
	}
	s.budgetDefs = buildBudgetDefs(s.cfg)

	return s
}

func (s *settings) skip(kind, id, reason string) { s.skipped[object{kind, id}] = reason }

const alsoInConfig = "the config file has one with the same ID"

func (s *settings) addUpstreams(st *PersistedState) {
	for id, uc := range st.Upstreams {
		if _, ok := s.cfg.Upstreams[id]; ok {
			s.skip("upstream", id, alsoInConfig)

			continue
		}
		checked, err := config.CheckUpstream(id, uc)
		if err != nil {
			s.skip("upstream", id, err.Error())

			continue
		}
		s.cfg.Upstreams[id] = checked
	}

	// The list of the config files is used as a whole, because the order of its entries matters.
	if len(s.cfg.DefaultUpstreams) == 0 {
		for _, id := range st.DefaultUpstreams {
			if _, ok := s.cfg.Upstreams[id]; ok && !slices.Contains(s.cfg.DefaultUpstreams, id) {
				s.cfg.DefaultUpstreams = append(s.cfg.DefaultUpstreams, id)
			}
		}
	}
}

func (s *settings) addPools(st *PersistedState) {
	for id, pc := range st.Pools {
		if _, ok := s.cfg.Pools[id]; ok {
			s.skip("pool", id, alsoInConfig)

			continue
		}
		checked, err := config.CheckPool(id, pc)
		if err != nil {
			s.skip("pool", id, err.Error())

			continue
		}
		s.cfg.Pools[id] = checked
	}
}

func (s *settings) addBudgetsAndModels(st *PersistedState) {
	for id, b := range st.Budgets {
		if _, ok := s.cfg.Policy.Budgets[id]; ok {
			s.skip("budget", id, alsoInConfig)
		} else if err := s.cfg.CheckBudget(id, b); err != nil {
			s.skip("budget", id, err.Error())
		} else {
			s.cfg.Policy.Budgets[id] = b
		}
	}

	for id, mc := range st.Models {
		if _, ok := s.cfg.Models[id]; ok {
			s.skip("model", id, alsoInConfig)

			continue
		}
		checked, err := config.CheckModel(id, mc)
		if err != nil {
			s.skip("model", id, err.Error())

			continue
		}
		s.cfg.Models[id] = checked
	}
}

// warnings returns one text for each object without effect.
func (s *settings) warnings() []string {
	out := make([]string, 0, len(s.skipped))
	for o, reason := range s.skipped {
		out = append(out, fmt.Sprintf("ignoring %s %q in the state file: %s", o.kind, o.id, reason))
	}
	slices.Sort(out)

	return out
}

func cloneMap[M ~map[K]V, K comparable, V any](m M) M {
	if m == nil {
		return make(M)
	}

	return maps.Clone(m)
}

// clone returns a copy which can be changed without an effect on the original.
func (st *PersistedState) clone() PersistedState {
	next := *st
	next.PoolCapacityOverrides = cloneMap(st.PoolCapacityOverrides)
	next.UserPauses = cloneMap(st.UserPauses)
	next.ModelMemberEnabled = cloneMap(st.ModelMemberEnabled)
	next.ModelMemberChangedAt = cloneMap(st.ModelMemberChangedAt)
	next.UserModelAccess = slices.Clone(st.UserModelAccess)
	next.AccessLevels = cloneMap(st.AccessLevels)
	for id, levels := range next.AccessLevels {
		next.AccessLevels[id] = maps.Clone(levels)
	}
	next.BudgetResetAt = cloneMap(st.BudgetResetAt)
	next.BudgetEnforced = cloneMap(st.BudgetEnforced)
	for id, enforced := range next.BudgetEnforced {
		next.BudgetEnforced[id] = maps.Clone(enforced)
	}
	next.RuntimeUsers = cloneMap(st.RuntimeUsers)
	next.RuntimeClients = cloneMap(st.RuntimeClients)
	next.RemovedUsers = slices.Clone(st.RemovedUsers)
	next.Announcements = cloneMap(st.Announcements)
	next.Upstreams = cloneMap(st.Upstreams)
	next.DefaultUpstreams = slices.Clone(st.DefaultUpstreams)
	next.Pools = cloneMap(st.Pools)
	next.Budgets = cloneMap(st.Budgets)
	next.Models = cloneMap(st.Models)

	return next
}

// OnConfigChange sets a function which gets the config before and after each change of an object. It is never called
// twice at the same time.
func (e *Engine) OnConfigChange(fn func(before, after config.Config)) {
	e.changeMu.Lock()
	defer e.changeMu.Unlock()

	e.onConfigChange = fn
}

// Config returns the config files together with the objects of the state file. The result must not be changed.
func (e *Engine) Config() config.Config {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.configLocked()
}

func (e *Engine) configLocked() config.Config {
	cfg := e.cfg
	cfg.Clients = e.base.Clients // without those for the sign-in identities

	return cfg
}

// change applies a change of the state as a whole or not at all. When fn returns an error, an object would have no
// effect, or the state cannot be saved, everything stays as it is. The passed function runs with e.mu held.
func (e *Engine) change(fn func(st *PersistedState) error) error {
	e.changeMu.Lock()
	defer e.changeMu.Unlock()

	e.mu.Lock()
	before := e.configLocked()
	cancels, err := e.changeLocked(fn)
	after := e.configLocked()
	e.mu.Unlock()
	if err != nil {
		return err
	}

	for _, cancel := range cancels {
		cancel()
	}
	if e.onConfigChange != nil {
		e.onConfigChange(before, after)
	}

	return nil
}

func (e *Engine) changeLocked(fn func(st *PersistedState) error) ([]context.CancelFunc, error) {
	st := e.state.clone()
	if err := fn(&st); err != nil {
		return nil, err
	}

	next := newSettings(e.base, &st)
	for o, reason := range next.skipped {
		if _, before := e.skipped[o]; !before {
			return nil, fmt.Errorf("%w: %s", ErrInvalidSetting, reason)
		}
	}
	dropUnusedPools(&st, next.poolMap)

	if err := e.saveState(&st); err != nil {
		return nil, err
	}

	old := e.settings
	e.state = st
	e.settings = next

	return e.applySettingsLocked(old), nil
}

// dropUnusedPools removes what is saved for pools without an upstream, so that a later pool with the same ID does not
// get it.
func dropUnusedPools(st *PersistedState, pools map[string]config.NamedPool) {
	unused := func(id string) bool { _, ok := pools[id]; return !ok }
	maps.DeleteFunc(st.AccessLevels, func(id string, _ map[string]UserAccessLevel) bool { return unused(id) })
	maps.DeleteFunc(st.PoolCapacityOverrides, func(id string, _ PoolCapacityOverride) bool { return unused(id) })
	maps.DeleteFunc(st.Pools, func(id string, _ config.PoolConfig) bool { return unused(id) })
}

// applySettingsLocked forgets what belonged to removed users and upstreams, and starts or denies waiting requests. The
// caller must call the returned functions without the lock.
func (e *Engine) applySettingsLocked(old settings) []context.CancelFunc {
	for uid := range old.cfg.Users {
		if _, ok := e.cfg.Users[uid]; !ok {
			delete(e.budgetBuckets, uid)
			delete(e.userLastActive, uid)
			delete(e.userSessionReqs, uid)
			delete(e.userSessionToks, uid)
		}
	}
	if len(e.budgetDefs) == 0 {
		clear(e.budgetBuckets) // the next budget reads the usage from the history again
	}
	for id, before := range old.cfg.Upstreams {
		after, ok := e.cfg.Upstreams[id]
		if !ok || !after.SameAddress(before) || after.Type != before.Type {
			e.forgetUpstreamLocked(id)
		}
	}
	e.discoveredModels = slices.DeleteFunc(slices.Clone(e.discoveredModels), func(m string) bool {
		id, name := config.SplitModelID(m)

		return !e.cfg.Upstreams[id].OffersModel(name)
	})
	e.updateShortNamesLocked()
	e.rebuildRuntimeKeyIndexLocked()

	var cancels []context.CancelFunc
	for _, req := range e.active {
		_, _, clientOK := e.clientLocked(req.clientID)
		pool := e.poolOf(req.model)
		if pool != "" {
			req.poolID = pool // it uses the memory and a slot of the new pool from now on
		}
		if (!clientOK || pool == "") && req.cancel != nil {
			cancels = append(cancels, req.cancel)
		}
	}
	for id, t := range e.turns {
		if !hasKey(e.poolMap, id) {
			if t.timer != nil {
				t.timer.Stop()
			}
			delete(e.turns, id)
		}
	}
	e.dispatchAllLocked()

	return cancels
}

// forgetUpstreamLocked removes what the last server at this address has reported.
func (e *Engine) forgetUpstreamLocked(id string) {
	delete(e.upstreamHealth, id)
	delete(e.upstreamAnswered, id)
	delete(e.upstreamRuntime, id)
	delete(e.memoryLimits, id)
	maps.DeleteFunc(e.modelSizes, func(m string, _ int64) bool { return isOnUpstream(m, id) })
	e.discoveredModels = slices.DeleteFunc(
		slices.Clone(e.discoveredModels),
		func(m string) bool { return isOnUpstream(m, id) },
	)
}

// offersModel reports whether the upstream of the model exists and is set to offer it.
func (s *settings) offersModel(model string) bool {
	id, name := config.SplitModelID(model)
	uc, ok := s.cfg.Upstreams[id]

	return ok && uc.OffersModel(name)
}

func isOnUpstream(model, upstreamID string) bool {
	id, _ := config.SplitModelID(model)

	return id == upstreamID
}

// newID returns the requested ID, or a free one which is made from the name.
func newID(requested, name, fallback string, taken func(id string) bool) (string, error) {
	if requested != "" {
		if !config.IsValidID(requested) {
			return "", fmt.Errorf(
				"%w: the ID %q can only have lowercase letters, digits and single underscores",
				ErrInvalidSetting,
				requested,
			)
		}
		if taken(requested) {
			return "", fmt.Errorf("%q %w", requested, ErrExists)
		}

		return requested, nil
	}

	id := config.IDFromName(name)
	if id == "" {
		id = fallback
	}
	for base, n := id, 2; taken(id); n++ {
		id = fmt.Sprintf("%s_%d", base, n)
	}

	return id, nil
}

// NewUpstream represents an upstream which an admin adds.
type NewUpstream struct {
	config.UpstreamConfig

	ID         string // made from the name when it is empty
	ShortNames bool   // whether clients can leave out the ID of the upstream in the names of its models
}

// AddUpstream adds an upstream to the state file and returns its ID.
func (e *Engine) AddUpstream(in NewUpstream) (string, error) {
	var id string
	err := e.change(func(st *PersistedState) error {
		var err error
		id, err = newID(in.ID, in.Name, cmp.Or(in.Type, "upstream"), func(id string) bool {
			// The pool of a removed upstream is free. The same upstream can come back to it.
			return hasKey(e.base.Pools, id) || hasKey(st.Upstreams, id) || hasKey(e.cfg.Upstreams, id)
		})
		if err != nil {
			return err
		}

		return e.putUpstreamLocked(st, id, in.UpstreamConfig, &in.ShortNames)
	})

	return id, err
}

func hasKey[V any](m map[string]V, id string) bool {
	_, ok := m[id]

	return ok
}

// UpstreamEdit contains the changes of an upstream. Fields without a value stay as they are.
type UpstreamEdit struct {
	Name                *string
	Type                *string
	URL                 *string
	APIKey              *string // an empty one removes it
	Pool                *string // an empty one means the own pool of the upstream
	DefaultModelKind    *string
	Models              *[]string
	DefaultMemberAccess *config.MemberAccess
	ShortNames          *bool
}

// UpdateUpstream changes an upstream of the state file. The API key belongs to one address, so a new address without
// a new key removes it.
func (e *Engine) UpdateUpstream(id string, edit UpstreamEdit) error {
	return e.change(func(st *PersistedState) error {
		uc, err := managed(st.Upstreams, e.base.Upstreams, id, ErrUnknownUpstream)
		if err != nil {
			return err
		}
		set(&uc.Name, edit.Name)
		set(&uc.Type, edit.Type)
		if edit.Type != nil && config.IsProvider(uc.Type) {
			uc.URL = "" // a provider has a fixed address
		}
		set(&uc.URL, edit.URL)
		set(&uc.Pool, edit.Pool)
		set(&uc.DefaultModelKind, edit.DefaultModelKind)
		set(&uc.Models, edit.Models)
		set(&uc.DefaultMemberAccess, edit.DefaultMemberAccess)
		if edit.APIKey != nil {
			uc.APIKey = *edit.APIKey
		} else if checked, err := config.CheckUpstream(id, uc); err != nil || !checked.SameAddress(e.cfg.Upstreams[id]) {
			uc.APIKey = ""
		}

		return e.putUpstreamLocked(st, id, uc, edit.ShortNames)
	})
}

func set[T any](dst, value *T) {
	if value != nil {
		*dst = *value
	}
}

// CheckManagedUpstream is config.CheckUpstream with the stricter rules for the upstreams which admins add. The address
// of a provider is fixed, so that its API key cannot go to a place which no page shows.
func CheckManagedUpstream(id string, uc config.UpstreamConfig) (config.UpstreamConfig, error) {
	if config.IsProvider(uc.Type) && strings.TrimSpace(uc.URL) != "" {
		return uc, fmt.Errorf("%w: the type %q has a fixed address, so leave out the URL", ErrInvalidSetting, uc.Type)
	}
	uc, err := config.CheckUpstream(id, uc)
	if err != nil {
		return uc, fmt.Errorf("%w: %w", ErrInvalidSetting, err)
	}
	base, err := config.APIBase(uc.URL)
	if err != nil || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return uc, fmt.Errorf("%w: the URL must not have a user name, a password or a query", ErrInvalidSetting)
	}

	return uc, nil
}

func (e *Engine) putUpstreamLocked(
	st *PersistedState, id string, uc config.UpstreamConfig, shortNames *bool,
) error {
	uc, err := CheckManagedUpstream(id, uc)
	if err != nil {
		return err
	}
	if config.IsProvider(uc.Type) {
		uc.URL = ""
	}
	uc.APIKey = strings.TrimSpace(uc.APIKey)
	if uc.Pool == id {
		uc.Pool = ""
	}
	if uc.Pool != "" && !hasKey(e.poolMap, uc.Pool) {
		return fmt.Errorf("%w: %w %q", ErrInvalidSetting, ErrPoolNotFound, uc.Pool)
	}
	st.Upstreams[id] = uc

	if shortNames == nil || *shortNames == slices.Contains(e.cfg.DefaultUpstreams, id) {
		return nil
	}
	if len(e.base.DefaultUpstreams) > 0 {
		return fmt.Errorf("%w: default_upstreams %w", ErrInvalidSetting, ErrConfigOwned)
	}
	st.DefaultUpstreams = slices.DeleteFunc(st.DefaultUpstreams, func(d string) bool { return d == id })
	if *shortNames {
		st.DefaultUpstreams = append(st.DefaultUpstreams, id)
	}

	return nil
}

// DeleteUpstream removes an upstream with everything which is saved about its models, and cancels its requests.
func (e *Engine) DeleteUpstream(id string) error {
	return e.change(func(st *PersistedState) error {
		if _, err := managed(st.Upstreams, e.base.Upstreams, id, ErrUnknownUpstream); err != nil {
			return err
		}
		delete(st.Upstreams, id)
		st.DefaultUpstreams = slices.DeleteFunc(st.DefaultUpstreams, func(d string) bool { return d == id })
		maps.DeleteFunc(st.Models, func(m string, _ config.ModelConfig) bool { return isOnUpstream(m, id) })
		maps.DeleteFunc(st.ModelMemberEnabled, func(m string, _ bool) bool { return isOnUpstream(m, id) })
		maps.DeleteFunc(st.ModelMemberChangedAt, func(m string, _ time.Time) bool { return isOnUpstream(m, id) })
		st.UserModelAccess = slices.DeleteFunc(st.UserModelAccess, func(r UserModelAccessRule) bool {
			return isOnUpstream(r.Model, id)
		})
		for _, uc := range st.Upstreams {
			if uc.Pool == id && !hasKey(e.base.Pools, id) { // the other upstreams stay in it
				pc := st.Pools[id]
				pc.Name = cmp.Or(pc.Name, e.poolMap[id].Name)
				st.Pools[id] = pc
			}
		}

		return nil
	})
}

// managed returns an object of the state file, or the reason why it cannot be changed.
func managed[V any](inState, inConfig map[string]V, id string, unknown error) (V, error) {
	v, ok := inState[id]
	switch {
	case hasKey(inConfig, id):
		return v, fmt.Errorf("%q %w", id, ErrConfigOwned)
	case !ok:
		return v, fmt.Errorf("%w %q", unknown, id)
	}

	return v, nil
}

// SetPool changes the name and the limits of a pool which is not in the config files.
func (e *Engine) SetPool(id string, pc config.PoolConfig) error {
	return e.change(func(st *PersistedState) error {
		if hasKey(e.base.Pools, id) {
			return fmt.Errorf("pool %q %w", id, ErrConfigOwned)
		}
		if !hasKey(e.poolMap, id) {
			return fmt.Errorf("%w %q", ErrPoolNotFound, id)
		}
		checked, err := config.CheckPool(id, pc)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSetting, err)
		}
		if checked.Name == cmp.Or(e.cfg.Upstreams[id].Name, id) { // so that it changes with the upstream
			checked.Name = ""
		}
		st.Pools[id] = checked.WithoutDefaults()
		delete(st.PoolCapacityOverrides, id)

		return nil
	})
}

// SetBudget adds or replaces a budget which is not in the config files.
func (e *Engine) SetBudget(id string, b config.BudgetConfig) error {
	return e.change(func(st *PersistedState) error {
		if hasKey(e.base.Policy.Budgets, id) {
			return fmt.Errorf("budget %q %w", id, ErrConfigOwned)
		}
		if err := e.cfg.CheckBudget(id, b); err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSetting, err)
		}
		st.Budgets[id] = b

		return nil
	})
}

// DeleteBudget removes a budget and what is saved about it for single users.
func (e *Engine) DeleteBudget(id string) error {
	return e.change(func(st *PersistedState) error {
		if _, err := managed(st.Budgets, e.base.Policy.Budgets, id, ErrUnknownBudget); err != nil {
			return err
		}
		delete(st.Budgets, id)
		for uid, enforced := range st.BudgetEnforced {
			delete(enforced, id)
			if len(enforced) == 0 {
				delete(st.BudgetEnforced, uid)
			}
		}

		return nil
	})
}

// SetModelDetails replaces the details of a model which are not in the config files. Empty details remove the entry.
func (e *Engine) SetModelDetails(id string, mc config.ModelConfig) error {
	return e.change(func(st *PersistedState) error {
		if hasKey(e.base.Models, id) {
			return fmt.Errorf("model %q %w", id, ErrConfigOwned)
		}
		if !e.isDiscoveredLocked(id) && !slices.Contains(e.savedModelsLocked(), id) {
			return fmt.Errorf("%w %q", ErrUnknownModel, id)
		}
		if mc.Memory < 0 {
			return fmt.Errorf("%w: the memory must not be negative", ErrInvalidSetting)
		}
		details, err := config.CheckModel(id, mc)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrInvalidSetting, err)
		}
		for _, link := range []string{mc.URL, mc.Scores.URL} {
			if config.RedactURLKeepQuery(link) != strings.TrimSpace(link) {
				return fmt.Errorf("%w: a link must not have a user name or a password", ErrInvalidSetting)
			}
		}
		if reflect.ValueOf(details).IsZero() {
			delete(st.Models, id)
		} else {
			st.Models[id] = details
		}

		return nil
	})
}

// UserEdit contains the changes of a user. Fields without a value stay as they are.
type UserEdit struct {
	Name     *string
	Role     *config.Role
	Identity *string // an empty one removes it
}

// AddUser adds a user to the state file and returns their ID, which is made from the name when it is empty.
func (e *Engine) AddUser(id string, edit UserEdit) (string, error) {
	requested := id
	err := e.change(func(st *PersistedState) error {
		ru := RuntimeUser{Role: config.RoleMember, CreatedAt: e.now().UTC()}
		if edit.Name == nil {
			return ErrInvalidDisplayName
		}
		var err error
		id, err = newID(id, *edit.Name, "user", func(id string) bool {
			// An admin can bring back a removed user with their history, but only on purpose.
			isRemoved := requested == "" && slices.Contains(st.RemovedUsers, id)

			return hasKey(e.cfg.Users, id) || hasKey(st.RuntimeUsers, id) || isRemoved
		})
		if err != nil {
			return err
		}
		if err := e.editUserLocked(id, &ru, edit); err != nil {
			return err
		}
		st.RuntimeUsers[id] = ru
		st.RemovedUsers = slices.DeleteFunc(st.RemovedUsers, func(uid string) bool { return uid == id })
		// The history can have an earlier user with this ID.
		if len(e.budgetDefs) > 0 {
			st.BudgetResetAt[id] = ru.CreatedAt
		}

		return nil
	})

	return id, err
}

// UpdateUser changes a user of the state file.
func (e *Engine) UpdateUser(id string, edit UserEdit) error {
	return e.change(func(st *PersistedState) error {
		ru, err := e.managedUserLocked(st, id)
		if err != nil {
			return err
		}
		if err := e.editUserLocked(id, &ru, edit); err != nil {
			return err
		}
		st.RuntimeUsers[id] = ru

		return nil
	})
}

func (e *Engine) managedUserLocked(st *PersistedState, id string) (RuntimeUser, error) {
	if !hasKey(e.cfg.Users, id) {
		return RuntimeUser{}, fmt.Errorf("%w %q", ErrUnknownUser, id)
	}
	if !e.managedUsers[id] {
		return RuntimeUser{}, fmt.Errorf("user %q %w", id, ErrConfigOwned)
	}

	return st.RuntimeUsers[id], nil
}

func (e *Engine) editUserLocked(id string, ru *RuntimeUser, edit UserEdit) error {
	if edit.Name != nil {
		ru.Name = cleanDisplayName(*edit.Name)
		if ru.Name == "" {
			return ErrInvalidDisplayName
		}
		for uid, other := range e.cfg.Users {
			if uid != id && strings.EqualFold(strings.TrimSpace(other.Name), ru.Name) {
				return fmt.Errorf("%w: %q", ErrDisplayNameTaken, ru.Name)
			}
		}
	}
	if edit.Role != nil {
		if *edit.Role != config.RoleAdmin && *edit.Role != config.RoleMember {
			return fmt.Errorf("%w: the role must be %q or %q", ErrInvalidSetting, config.RoleAdmin, config.RoleMember)
		}
		ru.Role = *edit.Role
	}
	if edit.Identity == nil {
		return nil
	}

	ru.Identity = strings.TrimSpace(*edit.Identity)
	if ru.Identity == "" {
		return nil
	}
	if e.base.TrustedProxyListen == "" {
		return fmt.Errorf("%w: a sign-in identity needs trusted_proxy_listen in the config file", ErrInvalidSetting)
	}
	if info, ok := e.lookupTrustedClientLocked(strings.ToLower(ru.Identity)); ok && info.UserID != id {
		return fmt.Errorf("%w: %s already has this sign-in identity", ErrInvalidSetting, info.UserName)
	}

	return nil
}

// DeleteUser removes a user of the state file with their API keys and everything which is saved about them, and cancels
// their requests.
func (e *Engine) DeleteUser(id string) error {
	return e.change(func(st *PersistedState) error {
		if _, err := e.managedUserLocked(st, id); err != nil {
			return err
		}
		delete(st.RuntimeUsers, id)
		if !slices.Contains(st.RemovedUsers, id) {
			st.RemovedUsers = append(st.RemovedUsers, id)
		}
		delete(st.UserPauses, id)
		delete(st.BudgetResetAt, id)
		delete(st.BudgetEnforced, id)
		for _, levels := range st.AccessLevels {
			delete(levels, id)
		}
		maps.DeleteFunc(st.RuntimeClients, func(_ string, rc RuntimeClient) bool { return rc.User == id })
		st.UserModelAccess = slices.DeleteFunc(st.UserModelAccess, func(r UserModelAccessRule) bool {
			return r.User == id
		})

		return nil
	})
}
