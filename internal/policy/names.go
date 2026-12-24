package policy

import (
	"errors"
	"fmt"
	"strings"

	"github.com/utkuozdemir/kapi/internal/config"
)

// ErrUpstreamUnknown is returned when an upstream which could have the model has not answered since the start.
var ErrUpstreamUnknown = errors.New("upstream has not answered yet")

// LookupModel returns the full name of the model which a client means. ADR 0018 explains the order.
func (e *Engine) LookupModel(name string) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	id, err := e.lookupModelLocked(name)
	upstreamID, _ := config.SplitModelID(name)
	if _, isFullName := e.upstreamPools[upstreamID]; err == nil || isFullName {
		return id, err
	}

	for _, prefix := range e.cfg.StripModelPrefixes {
		if rest, ok := strings.CutPrefix(name, prefix); ok && prefix != "" {
			return e.lookupModelLocked(rest)
		}
	}

	return "", err
}

func (e *Engine) lookupModelLocked(name string) (string, error) {
	upstreamID, rest := config.SplitModelID(name)
	if _, ok := e.upstreamPools[upstreamID]; ok {
		if id, found := e.modelOnLocked(upstreamID, rest); found {
			return id, nil
		}
		if !e.upstreamAnswered[upstreamID] {
			return "", fmt.Errorf("%w: %q", ErrUpstreamUnknown, upstreamID)
		}

		return "", fmt.Errorf("%w %q", ErrUnknownModel, name)
	}

	err := fmt.Errorf("%w %q", ErrUnknownModel, name)
	for _, id := range e.cfg.DefaultUpstreams {
		if model, found := e.modelOnLocked(id, name); found {
			return model, nil
		}
		if !e.upstreamAnswered[id] {
			err = fmt.Errorf("%w: %q", ErrUpstreamUnknown, id)
		}
	}

	return "", err
}

// modelOnLocked finds a model by its name on one upstream. Ollama adds the tag "latest" to a name without a tag.
func (e *Engine) modelOnLocked(upstreamID, name string) (string, bool) {
	id := config.ModelID(upstreamID, name)
	if e.isDiscoveredLocked(id) {
		return id, true
	}
	if e.cfg.Upstreams[upstreamID].Type == "ollama" && e.isDiscoveredLocked(id+":latest") {
		return id + ":latest", true
	}

	return "", false
}

// updateShortNamesLocked must run when the discovered models change.
func (e *Engine) updateShortNamesLocked() {
	e.shortNames = make(map[string]string)
	for _, id := range e.discoveredModels {
		_, name := config.SplitModelID(id)
		if found, err := e.lookupModelLocked(name); err == nil && found == id {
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
