package policy

import (
	"cmp"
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
	// ErrInvalidDisplayName reports that a requested display name is empty after sanitization.
	ErrInvalidDisplayName = errors.New("display name must not be empty")
	// ErrDisplayNameTaken reports that another user already uses the requested display name.
	ErrDisplayNameTaken = errors.New("display name is already in use")
)

// RuntimeUser is a User of the state file, added by an admin or automatically at the first sign-in.
// The Client for the sign-in identity (<id>_trusted) is derived in memory and never stored in runtime_clients.
type RuntimeUser struct {
	Name      string      `yaml:"name"`
	Role      config.Role `yaml:"role,omitempty"` // member when it is empty
	Identity  string      `yaml:"identity,omitempty"`
	CreatedAt time.Time   `yaml:"created_at"`
}

// addedAutomatically reports whether the ID is the one which a user gets at their first sign-in.
func (ru RuntimeUser) addedAutomatically(id string) bool {
	return ru.Identity != "" && id == deriveProvisionedUserID(strings.ToLower(ru.Identity))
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

// addUsers must run after the clients of the config files are complete.
func (s *settings) addUsers(st *PersistedState) {
	inConfig := maps.Clone(s.cfg.Users)
	usedNames := make(map[string]bool, len(inConfig))
	identities := make(map[string]string, len(inConfig)) // the user of each identity
	for uid, u := range inConfig {
		usedNames[nameKey(u.Name)] = true
		if u.Identity != "" {
			identities[strings.ToLower(u.Identity)] = uid
		}
	}

	added := 0
	for _, uid := range slices.Sorted(maps.Keys(st.RuntimeUsers)) {
		ru := st.RuntimeUsers[uid]
		ru.Identity = strings.TrimSpace(ru.Identity)
		identity := strings.ToLower(ru.Identity)
		cid := config.TrustedClientID(uid)
		automatic := ru.addedAutomatically(uid)

		if u, ok := inConfig[uid]; ok && identity != "" && identity == strings.ToLower(u.Identity) {
			continue // somebody moved the user to the config file
		} else if ok {
			s.collidedUsers[uid] = true
			s.skip("user", uid, alsoInConfig)

			continue
		}

		var reason string
		switch {
		case !config.IsValidID(uid):
			reason = "invalid user ID"
		case ru.Role != "" && ru.Role != config.RoleAdmin && ru.Role != config.RoleMember:
			reason = fmt.Sprintf("invalid role %q", ru.Role)
		case len(identity) > maxIdentityBytes || hasControlChar(identity):
			reason = "invalid identity"
		case automatic && added >= maxAutoProvisionedUsers:
			s.collidedUsers[uid] = true
			reason = fmt.Sprintf("limit of %d automatically added users reached", maxAutoProvisionedUsers)
		case identity != "" && identities[identity] != "":
			reason = fmt.Sprintf("user %q already has this identity", identities[identity])
		case identity != "" && hasClient(s.cfg.Clients, cid):
			reason = fmt.Sprintf("the config file has a client with the ID %q", cid)
		}
		if reason != "" {
			s.skip("user", uid, reason)

			continue
		}

		if automatic {
			added++
		}
		tag := cmp.Or(identity, uid)
		name := disambiguateDisplayName(cleanDisplayName(ru.Name), tag, usedNames)
		if name == "" {
			name = disambiguateDisplayName(deriveDisplayName(cmp.Or(ru.Identity, uid), ""), tag, usedNames)
		}
		usedNames[nameKey(name)] = true
		s.cfg.Users[uid] = config.UserConfig{
			Name:     name,
			Role:     cmp.Or(ru.Role, config.RoleMember),
			Identity: ru.Identity,
		}
		if identity != "" {
			identities[identity] = uid
			s.cfg.Clients[cid] = config.ClientConfig{User: uid}
		}
		s.managedUsers[uid] = true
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

// ResolveTrustedIdentity returns the user with an identity from trusted_header. When nobody has it and
// trusted_auto_provision is on, it adds a new member.
func (e *Engine) ResolveTrustedIdentity(rawIdent, rawName string) (TrustedIdentityInfo, error) {
	ident := strings.TrimSpace(rawIdent)
	if ident == "" || len(ident) > maxIdentityBytes || hasControlChar(ident) {
		return TrustedIdentityInfo{}, ErrInvalidIdentity
	}
	if info, ok := e.LookupTrustedIdentity(ident); ok {
		return info, nil
	}
	mode := strings.ToLower(strings.TrimSpace(e.base.TrustedAutoProvision))
	if mode == "" || mode == config.TrustedAutoProvisionDisabled {
		return TrustedIdentityInfo{}, ErrUnknownIdentity
	}

	normIdent := strings.ToLower(ident)
	uid := deriveProvisionedUserID(normIdent)
	errAdded := errors.New("another request has added the user")
	err := e.change(func(st *PersistedState) error {
		if _, ok := e.lookupTrustedClientLocked(normIdent); ok {
			return errAdded
		}
		added := 0
		for id := range e.managedUsers {
			if st.RuntimeUsers[id].addedAutomatically(id) {
				added++
			}
		}
		if added >= maxAutoProvisionedUsers {
			return ErrUserLimitReached
		}
		if hasKey(e.cfg.Users, uid) || hasClient(e.cfg.Clients, config.TrustedClientID(uid)) {
			return ErrUnknownIdentity
		}

		usedNames := make(map[string]bool, len(e.cfg.Users))
		for _, u := range e.cfg.Users {
			usedNames[nameKey(u.Name)] = true
		}
		now := e.now().UTC()
		st.RuntimeUsers[uid] = RuntimeUser{
			Name:      disambiguateDisplayName(deriveDisplayName(ident, rawName), normIdent, usedNames),
			Identity:  ident,
			CreatedAt: now,
		}
		if len(e.budgetDefs) > 0 {
			st.BudgetResetAt[uid] = now
		}
		if mode == config.TrustedAutoProvisionPaused {
			st.UserPauses[uid] = &UserPause{Preset: "indef", Reason: "pending approval"}
		}

		return nil
	})
	if err != nil && !errors.Is(err, errAdded) {
		return TrustedIdentityInfo{}, err
	}

	info, ok := e.LookupTrustedIdentity(ident)
	if !ok {
		return TrustedIdentityInfo{}, ErrUnknownIdentity // an admin has removed the user in the meantime
	}
	info.Created = err == nil

	return info, nil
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

// nameKey makes "Alice" and "ALICE" the same name.
func nameKey(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

func disambiguateDisplayName(base, normIdent string, usedNames map[string]bool) string {
	name := strings.TrimSpace(base)
	if name == "" {
		return ""
	}
	if !usedNames[nameKey(name)] {
		return name
	}

	tagged := fmt.Sprintf("%s (%s)", name, shortIdentityHash(normIdent))
	if !usedNames[nameKey(tagged)] {
		return tagged
	}

	for n := 2; ; n++ {
		candidate := fmt.Sprintf("%s (%s %d)", name, shortIdentityHash(normIdent), n)
		if !usedNames[nameKey(candidate)] {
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
