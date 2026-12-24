package policy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/utkuozdemir/kapi/internal/config"
)

var (
	// ErrUpstreamUnknown is returned when an upstream which could have the model has not answered since the start.
	ErrUpstreamUnknown = errors.New("upstream has not answered yet")
	// ErrModelNotAllowed is returned when the model exists, but the user may not use it. Only admins may see the reason.
	ErrModelNotAllowed = errors.New("model is not enabled for this user")
)

// ReasonModelNotFound is the reason for a model which does not exist or which the user may not use.
const ReasonModelNotFound = "model_not_found"

// ModelNotFoundMessage is the same in both cases, so that it does not tell which models exist.
func ModelNotFoundMessage(name string) string {
	return fmt.Sprintf("model %q does not exist or is not enabled for your account", name)
}

// LookupModel returns the full name of the model which a user means. ADR 0018 explains the order.
func (e *Engine) LookupModel(userID, name string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	id, err := e.lookupModelLocked(userID, name)
	upstreamID, _ := config.SplitModelID(name)
	if _, isFullName := e.upstreamPools[upstreamID]; err != nil && !isFullName {
		for _, prefix := range e.cfg.StripModelPrefixes {
			if rest, ok := strings.CutPrefix(name, prefix); ok && prefix != "" {
				id, err = e.lookupModelLocked(userID, rest)

				break
			}
		}
	}
	if err != nil {
		return "", err
	}
	if !e.isModelAllowedForUserLocked(userID, id) {
		return "", fmt.Errorf("%w: %q", ErrModelNotAllowed, id)
	}

	return id, nil
}

func (e *Engine) lookupModelLocked(userID, name string) (string, error) {
	upstreamID, rest := config.SplitModelID(name)
	if _, ok := e.upstreamPools[upstreamID]; ok {
		if id, found := e.modelOnLocked(upstreamID, rest); found {
			return id, nil
		}
		if err := e.unansweredLocked(userID, upstreamID, rest); err != nil {
			return "", err
		}

		return "", fmt.Errorf("%w %q", ErrUnknownModel, name)
	}

	err := fmt.Errorf("%w %q", ErrUnknownModel, name)
	for _, id := range e.cfg.DefaultUpstreams {
		if model, found := e.modelOnLocked(id, name); found {
			return model, nil
		}
		if unanswered := e.unansweredLocked(userID, id, name); unanswered != nil {
			err = unanswered
		}
	}

	return "", err
}

// unansweredLocked returns an error when the upstream could have the model, but has not answered since the start. A
// user who may not use this model must not learn that the upstream exists.
func (e *Engine) unansweredLocked(userID, upstreamID, name string) error {
	if e.upstreamAnswered[upstreamID] {
		return nil
	}
	for _, id := range e.modelIDsLocked(upstreamID, name) {
		if e.isModelAllowedForUserLocked(userID, id) {
			return fmt.Errorf("%w: %q", ErrUpstreamUnknown, upstreamID)
		}
	}

	return fmt.Errorf("%w %q, and upstream %q has not answered yet", ErrUnknownModel, name, upstreamID)
}

func (e *Engine) modelOnLocked(upstreamID, name string) (string, bool) {
	for _, id := range e.modelIDsLocked(upstreamID, name) {
		if e.isDiscoveredLocked(id) {
			return id, true
		}
	}

	return "", false
}

// modelIDsLocked returns the full names which a name can have on an upstream. Ollama adds the tag "latest" to a name
// without a tag.
func (e *Engine) modelIDsLocked(upstreamID, name string) []string {
	id := config.ModelID(upstreamID, name)
	if e.cfg.Upstreams[upstreamID].Type == "ollama" {
		return []string{id, id + ":latest"}
	}

	return []string{id}
}

// updateShortNamesLocked must run when the discovered models change.
func (e *Engine) updateShortNamesLocked() {
	e.shortNames = make(map[string]string)
	for _, id := range e.discoveredModels {
		_, name := config.SplitModelID(id)
		if found, err := e.lookupModelLocked("", name); err == nil && found == id {
			e.shortNames[id] = name
		}
	}
}

// ModelName returns the name which clients get for a model: the short one when it leads to this model, otherwise the
// full one.
func (e *Engine) ModelName(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.modelNameLocked(id)
}

func (e *Engine) modelNameLocked(id string) string {
	if name, ok := e.shortNames[id]; ok {
		return name
	}

	return id
}
