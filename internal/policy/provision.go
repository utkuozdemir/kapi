package policy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"mime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	maxAutoProvisionedUsers = 64
	maxProvisionPrefixLen   = 20
	maxDisplayNameRunes     = 64
	maxIdentityBytes        = 256
	provisionHashHexLen     = 16
)

var (
	// ErrUnknownIdentity reports that the trusted header identity matches no user and auto-provisioning is disabled.
	ErrUnknownIdentity = errors.New("unknown identity")
	// ErrInvalidIdentity reports that the trusted header identity is empty or contains invalid characters.
	ErrInvalidIdentity = errors.New("invalid identity")
	// ErrUserLimitReached reports that the cap on auto-provisioned users has been reached.
	ErrUserLimitReached = errors.New("auto-provisioned user limit reached")
	// ErrStaticUser reports that a user declared in static config cannot be modified via the API.
	ErrStaticUser = errors.New("static user cannot be modified")
	// ErrInvalidDisplayName reports that a requested display name is empty after sanitization.
	ErrInvalidDisplayName = errors.New("display name must not be empty")
	// ErrDisplayNameTaken reports that another user already uses the requested display name.
	ErrDisplayNameTaken = errors.New("display name is already in use")
)

// RuntimeUser holds a persisted auto-provisioned User in state.yaml.
// Its trusted-header client ID (<id>_trusted) is derived in memory and never stored in runtime_clients.
type RuntimeUser struct {
	Name      string    `yaml:"name"`
	Identity  string    `yaml:"identity"`
	CreatedAt time.Time `yaml:"created_at"`
}

// TrustedIdentityInfo identifies a resolved caller on the trusted-header listener.
type TrustedIdentityInfo struct {
	ClientID string
	UserID   string
	UserName string
	Role     config.Role
	Created  bool
}

func shortIdentityHash(normIdent string) string {
	sum := sha256.Sum256([]byte(normIdent))

	return hex.EncodeToString(sum[:])[:6]
}

func (e *Engine) reconcileRuntimeUsers() []string {
	e.staticUsers = make(map[string]bool, len(e.cfg.Users))
	staticClients := make(map[string]bool, len(e.cfg.Clients))
	staticIdentities := make(map[string]string, len(e.cfg.Users))
	e.provisionedUsers = make(map[string]bool)
	e.suppressedClientIDs = make(map[string]bool)
	collidedUsers := make(map[string]bool)

	usedNames := make(map[string]bool, len(e.cfg.Users))
	for uid, u := range e.cfg.Users {
		e.staticUsers[uid] = true
		if name := strings.TrimSpace(u.Name); name != "" {
			usedNames[name] = true
		}
		if ident := strings.ToLower(u.Identity); ident != "" {
			staticIdentities[ident] = uid
		}
	}
	for cid := range e.cfg.Clients {
		staticClients[cid] = true
	}

	if len(e.state.RuntimeUsers) == 0 {
		return nil
	}

	ids := make([]string, 0, len(e.state.RuntimeUsers))
	for id := range e.state.RuntimeUsers {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	claimedIdents := make(map[string]string, len(e.state.RuntimeUsers))
	var warnings []string

	for _, uid := range ids {
		if warn := e.reconcileOneRuntimeUser(
			uid,
			e.state.RuntimeUsers[uid],
			staticClients,
			staticIdentities,
			usedNames,
			claimedIdents,
			collidedUsers,
		); warn != "" {
			warnings = append(warnings, warn)
		}
	}

	e.suppressCollidedClientsLocked(collidedUsers)

	return warnings
}

func (e *Engine) reconcileOneRuntimeUser(
	uid string,
	ru RuntimeUser,
	staticClients map[string]bool,
	staticIdentities map[string]string,
	usedNames map[string]bool,
	claimedIdents map[string]string,
	collidedUsers map[string]bool,
) string {
	rawIdent := strings.TrimSpace(ru.Identity)
	normIdent := strings.ToLower(rawIdent)

	if !runtimeClientIDPattern.MatchString(uid) {
		return fmt.Sprintf("ignoring persisted runtime user %q: invalid user ID", uid)
	}

	_, userExists := e.staticUsers[uid]
	if normIdent == "" || len(rawIdent) > maxIdentityBytes || hasControlChar(normIdent) {
		if userExists {
			collidedUsers[uid] = true
		}

		return fmt.Sprintf("ignoring persisted runtime user %q: invalid identity", uid)
	}

	staticIdentUser, identExists := staticIdentities[normIdent]
	if userExists && identExists && staticIdentUser == uid {
		// Valid promotion to static config: static definition wins silently.
		return ""
	}
	if userExists {
		collidedUsers[uid] = true

		return fmt.Sprintf("ignoring persisted runtime user %q: user ID collides with static config", uid)
	}
	if len(e.provisionedUsers) >= maxAutoProvisionedUsers {
		collidedUsers[uid] = true

		return fmt.Sprintf(
			"ignoring persisted runtime user %q: auto-provisioned user limit (%d) reached",
			uid,
			maxAutoProvisionedUsers,
		)
	}
	if identExists {
		return fmt.Sprintf("ignoring persisted runtime user %q: identity collides with static config", uid)
	}
	if prevUID, dup := claimedIdents[normIdent]; dup {
		return fmt.Sprintf("ignoring persisted runtime user %q: identity already claimed by %q", uid, prevUID)
	}

	cid := config.TrustedClientID(uid)
	if staticClients[cid] {
		return fmt.Sprintf(
			"ignoring persisted runtime user %q: derived client ID %q collides with static config",
			uid,
			cid,
		)
	}

	displayName := disambiguateDisplayName(cleanDisplayName(ru.Name), normIdent, usedNames)
	if displayName == "" {
		displayName = disambiguateDisplayName(deriveDisplayName(rawIdent, ""), normIdent, usedNames)
	}
	usedNames[displayName] = true
	claimedIdents[normIdent] = uid

	e.cfg.Users[uid] = config.UserConfig{
		Name:     displayName,
		Role:     config.RoleMember,
		Identity: rawIdent,
	}
	e.cfg.Clients[cid] = config.ClientConfig{User: uid}
	e.provisionedUsers[uid] = true

	return ""
}

func (e *Engine) suppressCollidedClientsLocked(collidedUsers map[string]bool) {
	if len(collidedUsers) == 0 {
		return
	}

	// Suppress only the pre-existing runtime clients belonging to collided or capped-out
	// runtime users, so future portal API keys minted by a static user keep working.
	for cid, rc := range e.state.RuntimeClients {
		if collidedUsers[rc.User] {
			e.suppressedClientIDs[cid] = true
		}
	}
}

func (e *Engine) lookupTrustedClientLocked(normIdent string) (TrustedIdentityInfo, bool) {
	for uid, u := range e.cfg.Users {
		if u.Identity != "" && strings.ToLower(u.Identity) == normIdent {
			return TrustedIdentityInfo{
				ClientID: config.TrustedClientID(uid),
				UserID:   uid,
				UserName: u.Name,
				Role:     u.Role,
				Created:  false,
			}, true
		}
	}

	return TrustedIdentityInfo{}, false
}

// LookupTrustedIdentity returns an existing static or auto-provisioned trusted-header identity
// without creating a new user.
func (e *Engine) LookupTrustedIdentity(rawIdent string) (TrustedIdentityInfo, bool) {
	ident := strings.TrimSpace(rawIdent)
	if ident == "" || len(ident) > maxIdentityBytes || hasControlChar(ident) {
		return TrustedIdentityInfo{}, false
	}
	normIdent := strings.ToLower(ident)

	e.mu.Lock()
	defer e.mu.Unlock()

	return e.lookupTrustedClientLocked(normIdent)
}

// ResolveTrustedIdentity looks up an identity from trusted_header and, when auto-provisioning
// is enabled, atomically creates and persists a new member User and derived <id>_trusted Client.
func (e *Engine) ResolveTrustedIdentity(rawIdent, rawName string) (TrustedIdentityInfo, error) {
	ident := strings.TrimSpace(rawIdent)
	if ident == "" || len(ident) > maxIdentityBytes || hasControlChar(ident) {
		return TrustedIdentityInfo{}, ErrInvalidIdentity
	}
	normIdent := strings.ToLower(ident)

	e.mu.Lock()
	defer e.mu.Unlock()

	if info, ok := e.lookupTrustedClientLocked(normIdent); ok {
		return info, nil
	}

	mode := strings.ToLower(strings.TrimSpace(e.cfg.TrustedAutoProvision))
	if mode == "" || mode == config.TrustedAutoProvisionDisabled {
		return TrustedIdentityInfo{}, ErrUnknownIdentity
	}

	if len(e.provisionedUsers) >= maxAutoProvisionedUsers {
		return TrustedIdentityInfo{}, ErrUserLimitReached
	}

	uid := deriveProvisionedUserID(normIdent)
	if _, exists := e.cfg.Users[uid]; exists {
		return TrustedIdentityInfo{}, ErrUnknownIdentity
	}
	cid := config.TrustedClientID(uid)
	if _, exists := e.cfg.Clients[cid]; exists {
		return TrustedIdentityInfo{}, ErrUnknownIdentity
	}

	usedNames := make(map[string]bool, len(e.cfg.Users))
	for _, u := range e.cfg.Users {
		usedNames[strings.TrimSpace(u.Name)] = true
	}
	displayName := disambiguateDisplayName(deriveDisplayName(ident, rawName), normIdent, usedNames)

	if e.state.RuntimeUsers == nil {
		e.state.RuntimeUsers = make(map[string]RuntimeUser)
	}
	prevRU, hadRU := e.state.RuntimeUsers[uid]
	e.state.RuntimeUsers[uid] = RuntimeUser{
		Name:      displayName,
		Identity:  ident,
		CreatedAt: e.now().UTC(),
	}

	var prevBudgetReset time.Time
	var hadBudgetReset bool
	setBudgetReset := len(e.budgetDefs) > 0
	if setBudgetReset {
		if e.state.BudgetResetAt == nil {
			e.state.BudgetResetAt = make(map[string]time.Time)
		}
		prevBudgetReset, hadBudgetReset = e.state.BudgetResetAt[uid]
		e.state.BudgetResetAt[uid] = e.now().UTC()
	}

	prevPause, hadPause := e.state.UserPauses[uid]
	if mode == config.TrustedAutoProvisionPaused {
		e.state.UserPauses[uid] = &UserPause{Preset: "indef", Reason: "pending approval"}
	}

	if err := e.saveStateLocked(); err != nil {
		e.rollbackProvisionLocked(
			uid,
			prevRU,
			hadRU,
			setBudgetReset,
			prevBudgetReset,
			hadBudgetReset,
			mode,
			prevPause,
			hadPause,
		)

		return TrustedIdentityInfo{}, err
	}

	e.cfg.Users[uid] = config.UserConfig{
		Name:     displayName,
		Role:     config.RoleMember,
		Identity: ident,
	}
	e.cfg.Clients[cid] = config.ClientConfig{User: uid}
	e.provisionedUsers[uid] = true

	return TrustedIdentityInfo{
		ClientID: cid,
		UserID:   uid,
		UserName: displayName,
		Role:     config.RoleMember,
		Created:  true,
	}, nil
}

func (e *Engine) rollbackProvisionLocked(
	uid string,
	prevRU RuntimeUser,
	hadRU bool,
	setBudgetReset bool,
	prevReset time.Time,
	hadReset bool,
	mode string,
	prevPause *UserPause,
	hadPause bool,
) {
	if hadRU {
		e.state.RuntimeUsers[uid] = prevRU
	} else {
		delete(e.state.RuntimeUsers, uid)
	}
	if setBudgetReset {
		if hadReset {
			e.state.BudgetResetAt[uid] = prevReset
		} else {
			delete(e.state.BudgetResetAt, uid)
		}
	}
	if mode != config.TrustedAutoProvisionPaused {
		return
	}
	if hadPause {
		e.state.UserPauses[uid] = prevPause
	} else {
		delete(e.state.UserPauses, uid)
	}
}

type deleteUserRollback struct {
	userID          string
	runtimeUser     RuntimeUser
	removedClients  map[string]RuntimeClient
	prevPause       *UserPause
	hadPause        bool
	prevBudgetReset time.Time
	hadBudgetReset  bool
	budgetEnforced  map[string]bool
	prevModelAccess []UserModelAccessRule
	prevLevels      map[string]map[string]UserAccessLevel
}

func (e *Engine) snapshotDeleteUserLocked(userID string, ru RuntimeUser) deleteUserRollback {
	rb := deleteUserRollback{
		userID:          userID,
		runtimeUser:     ru,
		removedClients:  make(map[string]RuntimeClient),
		prevModelAccess: e.state.UserModelAccess,
	}
	rb.prevLevels = e.dropAccessLevelsLocked(func(_, uid string, _ UserAccessLevel) bool { return uid == userID })
	rb.prevPause, rb.hadPause = e.state.UserPauses[userID]
	rb.prevBudgetReset, rb.hadBudgetReset = e.state.BudgetResetAt[userID]
	rb.budgetEnforced = e.state.BudgetEnforced[userID]
	for cid, rc := range e.state.RuntimeClients {
		if rc.User == userID {
			rb.removedClients[cid] = rc
			delete(e.state.RuntimeClients, cid)
		}
	}

	return rb
}

func (e *Engine) restoreDeleteUserLocked(rb deleteUserRollback) {
	e.state.RuntimeUsers[rb.userID] = rb.runtimeUser
	maps.Copy(e.state.RuntimeClients, rb.removedClients)
	if rb.hadPause {
		e.state.UserPauses[rb.userID] = rb.prevPause
	}
	if rb.hadBudgetReset {
		e.state.BudgetResetAt[rb.userID] = rb.prevBudgetReset
	}
	if len(rb.budgetEnforced) > 0 {
		e.state.BudgetEnforced[rb.userID] = rb.budgetEnforced
	}
	e.state.UserModelAccess = rb.prevModelAccess
	e.state.AccessLevels = rb.prevLevels
}

// DeleteProvisionedUser removes an auto-provisioned user, its owned portal API keys, and its
// persisted runtime state, rolling back everything if saving state.yaml fails.
func (e *Engine) DeleteProvisionedUser(userID string) error {
	e.mu.Lock()

	if e.staticUsers[userID] {
		e.mu.Unlock()

		return ErrStaticUser
	}

	ru, ok := e.state.RuntimeUsers[userID]
	if !ok || !e.provisionedUsers[userID] {
		e.mu.Unlock()

		return ErrUnknownUser
	}

	rb := e.snapshotDeleteUserLocked(userID, ru)

	delete(e.state.RuntimeUsers, userID)
	delete(e.state.UserPauses, userID)
	delete(e.state.BudgetResetAt, userID)
	delete(e.state.BudgetEnforced, userID)

	if len(e.state.UserModelAccess) > 0 {
		filtered := make([]UserModelAccessRule, 0, len(e.state.UserModelAccess))
		for _, rule := range e.state.UserModelAccess {
			if rule.User != userID {
				filtered = append(filtered, rule)
			}
		}
		if len(filtered) == 0 {
			e.state.UserModelAccess = nil
		} else {
			e.state.UserModelAccess = filtered
		}
	}

	if err := e.saveStateLocked(); err != nil {
		e.restoreDeleteUserLocked(rb)
		e.mu.Unlock()

		return err
	}

	delete(e.cfg.Users, userID)
	delete(e.cfg.Clients, config.TrustedClientID(userID))
	delete(e.provisionedUsers, userID)

	delete(e.budgetBuckets, userID)

	delete(e.userLastActive, userID)
	delete(e.userSessionReqs, userID)
	delete(e.userSessionToks, userID)

	e.rebuildRuntimeKeyIndexLocked()

	var cancels []context.CancelFunc
	for _, req := range e.active {
		if req.userID == userID && req.cancel != nil {
			cancels = append(cancels, req.cancel)
		}
	}
	e.dispatchAllLocked() // denies the waiting requests of the user

	e.mu.Unlock()

	for _, cancel := range cancels {
		cancel()
	}

	return nil
}

// RenameProvisionedUser updates the persisted display name of an auto-provisioned user.
// Static users declared in config cannot be renamed via the API.
func (e *Engine) RenameProvisionedUser(userID, rawName string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	u, ok := e.cfg.Users[userID]
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownUser, userID)
	}
	if !e.provisionedUsers[userID] {
		return "", ErrStaticUser
	}

	cleaned := cleanDisplayName(rawName)
	if cleaned == "" {
		return "", ErrInvalidDisplayName
	}

	for uid, other := range e.cfg.Users {
		if uid == userID {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(other.Name), cleaned) {
			return "", fmt.Errorf("%w: %q", ErrDisplayNameTaken, cleaned)
		}
	}

	if u.Name == cleaned {
		return cleaned, nil
	}

	prevRU, ok := e.state.RuntimeUsers[userID]
	if !ok {
		return "", ErrStaticUser
	}
	ru := prevRU
	ru.Name = cleaned
	e.state.RuntimeUsers[userID] = ru

	if err := e.saveStateLocked(); err != nil {
		e.state.RuntimeUsers[userID] = prevRU

		return "", err
	}

	u.Name = cleaned
	e.cfg.Users[userID] = u
	e.rebuildRuntimeKeyIndexLocked()

	return cleaned, nil
}

func deriveProvisionedUserID(normIdent string) string {
	local, _, _ := strings.Cut(normIdent, "@")
	var b strings.Builder
	prevUnderscore := true
	for _, r := range local {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	prefix := b.String()
	if len(prefix) > maxProvisionPrefixLen {
		prefix = prefix[:maxProvisionPrefixLen]
	}
	prefix = strings.TrimRight(prefix, "_")
	if prefix == "" {
		prefix = "user"
	}

	sum := sha256.Sum256([]byte(normIdent))
	fullHex := hex.EncodeToString(sum[:])

	return prefix + "_" + fullHex[:provisionHashHexLen]
}

func deriveDisplayName(rawIdent, rawName string) string {
	var candidate string
	if trimmed := strings.TrimSpace(rawName); trimmed != "" {
		dec := new(mime.WordDecoder)
		if decoded, err := dec.DecodeHeader(trimmed); err == nil {
			candidate = decoded
		} else {
			candidate = trimmed
		}
	}

	candidate = cleanDisplayName(candidate)
	if candidate != "" {
		return candidate
	}

	local, _, _ := strings.Cut(strings.TrimSpace(rawIdent), "@")
	if cleaned := cleanDisplayName(local); cleaned != "" {
		return cleaned
	}

	if cleaned := cleanDisplayName(rawIdent); cleaned != "" {
		return cleaned
	}

	return "user"
}

func cleanDisplayName(s string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if utf8.RuneCountInString(cleaned) > maxDisplayNameRunes {
		runes := []rune(cleaned)
		cleaned = strings.TrimSpace(string(runes[:maxDisplayNameRunes]))
	}

	return cleaned
}

func disambiguateDisplayName(base, normIdent string, usedNames map[string]bool) string {
	name := strings.TrimSpace(base)
	if name == "" {
		return ""
	}
	if !usedNames[name] {
		return name
	}

	tagged := fmt.Sprintf("%s (%s)", name, shortIdentityHash(normIdent))
	if !usedNames[tagged] {
		return tagged
	}

	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s (%s %d)", name, shortIdentityHash(normIdent), n)
		if !usedNames[candidate] {
			return candidate
		}
	}
}

func hasControlChar(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}

	return false
}
