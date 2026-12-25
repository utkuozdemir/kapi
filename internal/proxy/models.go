package proxy

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request, cl clientEntry) {
	items, ok := s.modelItems(w, r, cl, "")
	if !ok {
		return
	}

	out, err := json.Marshal(struct {
		Object string            `json:"object"`
		Data   []json.RawMessage `json:"data"`
	}{
		Object: "list",
		Data:   items,
	})
	if err != nil {
		writeError(w, r, http.StatusInternalServerError, "internal_error", "failed to encode models", false)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

func (s *Server) handleModel(w http.ResponseWriter, r *http.Request, cl clientEntry, id string) {
	items, ok := s.modelItems(w, r, cl, id)
	if !ok {
		return
	}
	if len(items) == 0 {
		writeError(w, r, http.StatusNotFound, policy.ReasonModelNotFound, policy.ModelNotFoundMessage(id), false)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(items[0])
}

// lastAnswers returns the last answers of the upstreams, in the order of their IDs.
func (s *Server) lastAnswers() []upstreamModels {
	s.modelsMu.RLock()
	defer s.modelsMu.RUnlock()

	out := make([]upstreamModels, 0, len(s.lastModels))
	for _, t := range s.upstreams {
		if answer, ok := s.lastModels[t.id]; ok {
			out = append(out, answer)
		}
	}

	return out
}

// modelItems returns the models which the client may see, or only the one with the given ID. It writes the error
// response and returns false when no upstream has answered since the start or the model is unknown.
func (s *Server) modelItems(
	w http.ResponseWriter,
	r *http.Request,
	cl clientEntry,
	id string,
) ([]json.RawMessage, bool) {
	if id != "" {
		model, err := s.lookupModel(r.Context(), cl.userID, id)
		if err != nil {
			writeLookupError(w, r, id, err)

			return nil, false
		}
		id = model
	}

	answers := s.lastAnswers()
	if len(answers) == 0 {
		s.askAgain(r.Context())
		answers = s.lastAnswers()
	}
	if len(answers) == 0 && s.engine.CanUseAnyUpstream(cl.userID) {
		writeError(w, r, http.StatusBadGateway, "upstream_error", "upstream unreachable", false)

		return nil, false
	}

	configured := s.engine.Config().Models
	items := []json.RawMessage{}
	for _, answer := range answers {
		for _, dm := range answer.models {
			if id != "" && dm.ID != id {
				continue
			}
			if !s.engine.IsModelAllowedForUser(cl.userID, dm.ID) {
				continue
			}
			meta := s.engine.ModelMetadata(dm)
			kind := cmp.Or(meta.Kind, string(config.ModelKindChat))
			if len(cl.modelKinds) > 0 && !slices.Contains(cl.modelKinds, kind) {
				continue
			}

			kindIsSet := configured[dm.ID].Kind != ""
			items = append(items, publicModelItem(answer.rawItems[dm.ID], s.engine.ModelName(dm.ID), meta, kindIsSet))
		}
	}

	return items, true
}

// publicModelItem sets the name and adds the limits and capabilities to a model of the upstream, with the field names of OpenRouter.
// Some clients ignore a model with an unexpected type in one of these fields, so such values are replaced or removed.
func publicModelItem(raw json.RawMessage, name string, meta policy.ModelMetadata, kindIsSet bool) json.RawMessage {
	var item map[string]json.RawMessage
	if err := json.Unmarshal(raw, &item); err != nil || item == nil {
		return raw
	}
	item["id"] = jsonOf(name)
	// Strict clients of OpenAI need these fields, and other providers leave them out.
	for field, value := range map[string]any{"object": "model", "created": 0, "owned_by": "kapi"} {
		if item[field] == nil {
			item[field] = jsonOf(value)
		}
	}
	delete(item, "endpoints") // paths of OpenRouter, which kapi does not have
	delete(item, "links")

	provider := jsonObject(item["top_provider"])
	deleteInvalidLimit(item, "context_length")
	deleteInvalidLimit(item, "max_input_tokens")
	deleteInvalidLimit(item, "max_output_tokens")
	deleteInvalidLimit(provider, "max_completion_tokens")

	if limit := meta.ContextWindow; limit > 0 {
		item["context_length"] = jsonOf(limit)
		replaceExisting(item, "context_window", limit)
		replaceExisting(item, "max_model_len", limit)

		if parseOptionalPositiveInt(item["max_input_tokens"]) > limit {
			item["max_input_tokens"] = jsonOf(limit)
		}
		if llamaMeta := jsonObject(item["meta"]); llamaMeta["n_ctx"] != nil {
			llamaMeta["n_ctx"] = jsonOf(limit)
			item["meta"] = jsonOf(llamaMeta)
		}
	}

	if limit := meta.MaxOutputTokens; limit > 0 {
		provider["max_completion_tokens"] = jsonOf(limit)
		replaceExisting(item, "max_output_tokens", limit)
		replaceExisting(item, "max_tokens", limit) // Anthropic
	}
	setOrDelete(item, "top_provider", provider)

	architecture := jsonObject(item["architecture"])
	inputs, inputsKnown := jsonStrings(architecture["input_modalities"])
	if vision := meta.Capabilities.Vision; vision != nil {
		if !inputsKnown {
			inputs = []string{"text"}
		}
		architecture["input_modalities"] = jsonOf(withValue(inputs, "image", vision))
	} else if !inputsKnown {
		delete(architecture, "input_modalities")
	}
	output := outputModality(meta.Kind)
	outputs, outputsKnown := jsonStrings(architecture["output_modalities"])
	switch {
	case output != "" && (!outputsKnown || (kindIsSet && !slices.Contains(outputs, output))):
		architecture["output_modalities"] = jsonOf([]string{output})
	case !outputsKnown:
		delete(architecture, "output_modalities")
	}
	setOrDelete(item, "architecture", architecture)

	// Clients read a missing "tools" as no tool support, so the list is only created when that is known.
	params, known := jsonStrings(item["supported_parameters"])
	if known || meta.Capabilities.Tools != nil {
		params = withValue(params, "tools", meta.Capabilities.Tools)
		params = withValue(params, "reasoning", meta.Capabilities.Reasoning)
		item["supported_parameters"] = jsonOf(params)
	} else {
		delete(item, "supported_parameters")
	}

	return jsonOf(item)
}

func outputModality(kind string) string {
	switch kind {
	case string(config.ModelKindChat):
		return "text"
	case string(config.ModelKindEmbedding):
		return "embeddings"
	default:
		return kind
	}
}

// withValue adds or removes a value, and changes nothing when present is nil.
func withValue(list []string, value string, present *bool) []string {
	switch {
	case present == nil:
	case !*present:
		list = slices.DeleteFunc(list, func(v string) bool { return v == value })
	case !slices.Contains(list, value):
		list = append(list, value)
	}
	if list == nil {
		return []string{}
	}

	return list
}

func jsonOf(v any) json.RawMessage {
	out, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}

	return out
}

// jsonObject returns an empty map when raw is not an object.
func jsonObject(raw json.RawMessage) map[string]json.RawMessage {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return make(map[string]json.RawMessage)
	}

	return obj
}

func jsonStrings(raw json.RawMessage) ([]string, bool) {
	var list []string
	err := json.Unmarshal(raw, &list)

	return list, err == nil && list != nil
}

func deleteInvalidLimit(item map[string]json.RawMessage, field string) {
	if parseOptionalPositiveInt(item[field]) == 0 {
		delete(item, field)
	}
}

func replaceExisting(item map[string]json.RawMessage, field string, value int) {
	if _, ok := item[field]; ok {
		item[field] = jsonOf(value)
	}
}

func setOrDelete(item map[string]json.RawMessage, field string, obj map[string]json.RawMessage) {
	if len(obj) == 0 {
		delete(item, field)

		return
	}
	item[field] = jsonOf(obj)
}
