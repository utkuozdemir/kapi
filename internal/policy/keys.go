package policy

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/utkuozdemir/kapi/internal/config"
)

const (
	// PortalMetricsClientLabel is the bounded Prometheus client label used for all
	// portal-created runtime API keys. Activity records keep the real client ID.
	PortalMetricsClientLabel = "_portal"

	apiKeyPrefix      = "kapi_"
	apiKeyRandBytes   = 32
	apiKeyPrefixChars = 13 // "kapi_" + first 8 base64url chars
	maxAPIKeyNameLen  = 64
	clientIDRandBytes = 4
)

var (
	// ErrAPIKeysDisabled reports that policy.max_user_api_keys is zero.
	ErrAPIKeysDisabled = errors.New("self-service API keys are disabled")
	// ErrAPIKeyLimitReached reports that the user already holds max_user_api_keys runtime keys.
	ErrAPIKeyLimitReached = errors.New("API key limit reached")
	// ErrUnknownAPIKey reports that the runtime API key client does not exist or belongs to another user.
	ErrUnknownAPIKey = errors.New("API key not found")
	// ErrInvalidAPIKeyName reports that the requested API key label is empty or too long.
	ErrInvalidAPIKeyName = errors.New("API key name must be 1 to 64 characters")
)

// RuntimeClient holds a persisted, runtime-created inference API key Client in state.yaml.
// The plaintext secret is returned once on creation and never stored.
type RuntimeClient struct {
	User      string    `yaml:"user"`
	Name      string    `yaml:"name"`
	Prefix    string    `yaml:"prefix"`
	KeySHA256 string    `yaml:"key_sha256"`
	CreatedAt time.Time `yaml:"created_at"`
}

// NewRuntimeClient returns what is saved about an API key.
func NewRuntimeClient(userID, name, key string, createdAt time.Time) RuntimeClient {
	digest := sha256.Sum256([]byte(key))

	return RuntimeClient{
		User:      userID,
		Name:      name,
		Prefix:    key[:min(len(key), apiKeyPrefixChars)],
		KeySHA256: hex.EncodeToString(digest[:]),
		CreatedAt: createdAt,
	}
}

// ClientKeySummary exposes non-secret display metadata for a runtime-created API key Client.
type ClientKeySummary struct {
	Name      string
	Prefix    string
	CreatedAt time.Time
}

// RuntimeKeyIdentity identifies the authenticated owner of a runtime API key.
type RuntimeKeyIdentity struct {
	ClientID string
	UserID   string
	UserName string
	Role     config.Role
}

// MaxUserAPIKeys returns the configured per-user cap on portal-created API keys.
func (e *Engine) MaxUserAPIKeys() int {
	return e.base.Policy.MaxUserAPIKeys
}

// AuthenticateRuntimeKey checks rawKey against the lock-free SHA-256 index of active runtime keys.
func (e *Engine) AuthenticateRuntimeKey(rawKey []byte) (RuntimeKeyIdentity, bool) {
	if !bytes.HasPrefix(rawKey, []byte(apiKeyPrefix)) {
		return RuntimeKeyIdentity{}, false
	}

	idx := e.runtimeKeyIndex.Load()
	if idx == nil || len(*idx) == 0 {
		return RuntimeKeyIdentity{}, false
	}

	digest := sha256.Sum256(rawKey)
	id, ok := (*idx)[digest]
	if !ok {
		return RuntimeKeyIdentity{}, false
	}

	return id, true
}

func (e *Engine) reconcileRuntimeClients() []string {
	if len(e.state.RuntimeClients) == 0 {
		e.rebuildRuntimeKeyIndexLocked()

		return nil
	}

	ids := make([]string, 0, len(e.state.RuntimeClients))
	for id := range e.state.RuntimeClients {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	var warnings []string
	for _, id := range ids {
		rc := e.state.RuntimeClients[id]
		var reason string
		switch {
		case !config.IsValidID(id):
			reason = "invalid client ID"
		case !hasUser(e.cfg.Users, rc.User):
			reason = fmt.Sprintf("owner user %q no longer exists", rc.User)
		case e.suppressedClientIDs[id]:
			reason = fmt.Sprintf("owner user %q was skipped at startup", rc.User)
		case hasClient(e.cfg.Clients, id):
			reason = "client ID collides with static config"
		case !isValidSHA256Hex(rc.KeySHA256):
			reason = "invalid key_sha256 digest"
		}
		if reason != "" {
			warnings = append(warnings, fmt.Sprintf("ignoring persisted runtime client %q: %s", id, reason))
		}
	}

	e.rebuildRuntimeKeyIndexLocked()

	return warnings
}

func hasUser(users map[string]config.UserConfig, id string) bool {
	_, ok := users[id]

	return ok
}

func hasClient(clients map[string]config.ClientConfig, id string) bool {
	_, ok := clients[id]

	return ok
}

func isValidSHA256Hex(s string) bool {
	b, err := hex.DecodeString(s)

	return err == nil && len(b) == sha256.Size
}

func (e *Engine) rebuildRuntimeKeyIndexLocked() {
	if len(e.state.RuntimeClients) == 0 {
		e.runtimeKeyIndex.Store(nil)

		return
	}

	idx := make(map[[sha256.Size]byte]RuntimeKeyIdentity, len(e.state.RuntimeClients))
	for cid, rc := range e.state.RuntimeClients {
		if !config.IsValidID(cid) || hasClient(e.cfg.Clients, cid) || e.suppressedClientIDs[cid] {
			continue
		}
		u, ok := e.cfg.Users[rc.User]
		if !ok {
			continue
		}
		rawDigest, err := hex.DecodeString(rc.KeySHA256)
		if err != nil || len(rawDigest) != sha256.Size {
			continue
		}
		var digest [sha256.Size]byte
		copy(digest[:], rawDigest)
		idx[digest] = RuntimeKeyIdentity{
			ClientID: cid,
			UserID:   rc.User,
			UserName: u.Name,
			Role:     u.Role,
		}
	}

	e.runtimeKeyIndex.Store(&idx)
}

func (e *Engine) clientLocked(clientID string) (userID, metricsClientID string, ok bool) {
	if cl, found := e.cfg.Clients[clientID]; found {
		return cl.User, clientID, true
	}
	if rc, found := e.state.RuntimeClients[clientID]; found && !e.suppressedClientIDs[clientID] {
		return rc.User, PortalMetricsClientLabel, true
	}

	return "", "", false
}

// CreateUserAPIKey is CreateAPIKey for users who create a key for themselves.
func (e *Engine) CreateUserAPIKey(userID, rawName string) (ClientSummary, string, error) {
	return e.createAPIKey(userID, rawName, func(st *PersistedState) error {
		if blocked, _ := e.isUserBlockedLocked(userID, e.now()); blocked {
			return ErrCallerPaused
		}

		limit := e.base.Policy.MaxUserAPIKeys
		if limit <= 0 {
			return ErrAPIKeysDisabled
		}

		count := 0
		for cid, rc := range st.RuntimeClients {
			if rc.User == userID && !e.suppressedClientIDs[cid] {
				count++
			}
		}
		if count >= limit {
			return ErrAPIKeyLimitReached
		}

		return nil
	})
}

// CreateAPIKey creates an API key for a user and saves only its SHA-256 hash. The key itself is returned once.
func (e *Engine) CreateAPIKey(userID, rawName string) (ClientSummary, string, error) {
	return e.createAPIKey(userID, rawName, func(*PersistedState) error { return nil })
}

func (e *Engine) createAPIKey(
	userID, rawName string, check func(st *PersistedState) error,
) (ClientSummary, string, error) {
	name := strings.TrimSpace(sanitizeReason(rawName))
	if name == "" || utf8.RuneCountInString(name) > maxAPIKeyNameLen {
		return ClientSummary{}, "", ErrInvalidAPIKeyName
	}

	secret, err := generateAPIKeySecret()
	if err != nil {
		return ClientSummary{}, "", fmt.Errorf("generate API key: %w", err)
	}
	client := NewRuntimeClient(userID, name, secret, e.now().UTC())
	key := ClientKeySummary{Name: name, Prefix: client.Prefix, CreatedAt: client.CreatedAt}

	var clientID string
	err = e.change(func(st *PersistedState) error {
		if !hasUser(e.cfg.Users, userID) {
			return ErrUnknownUser
		}
		if err := check(st); err != nil {
			return err
		}
		if clientID, err = e.nextRuntimeClientIDLocked(userID); err != nil {
			return err
		}
		st.RuntimeClients[clientID] = client

		return nil
	})
	if err != nil {
		return ClientSummary{}, "", err
	}

	return ClientSummary{ID: clientID, Key: &key}, secret, nil
}

// RevokeAPIKey removes an API key and cancels the requests which use it. If requiredOwner is not empty, the key must
// belong to this user.
func (e *Engine) RevokeAPIKey(clientID, requiredOwner string) error {
	return e.change(func(st *PersistedState) error {
		rc, ok := st.RuntimeClients[clientID]
		if !ok || (requiredOwner != "" && (rc.User != requiredOwner || e.suppressedClientIDs[clientID])) {
			return ErrUnknownAPIKey
		}
		delete(st.RuntimeClients, clientID)

		return nil
	})
}

func (e *Engine) nextRuntimeClientIDLocked(userID string) (string, error) {
	var buf [clientIDRandBytes]byte
	for range 16 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("generate client id: %w", err)
		}
		candidate := fmt.Sprintf("%s_key_%x", userID, buf[:])
		if _, exists := e.cfg.Clients[candidate]; exists {
			continue
		}
		if _, exists := e.state.RuntimeClients[candidate]; exists {
			continue
		}

		return candidate, nil
	}

	return "", errors.New("failed to allocate unique runtime client id")
}

func generateAPIKeySecret() (string, error) {
	var buf [apiKeyRandBytes]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}

	return apiKeyPrefix + base64.RawURLEncoding.EncodeToString(buf[:]), nil
}
