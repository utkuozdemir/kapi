package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const (
	runtimePollInterval  = 10 * time.Second
	runtimePollTimeout   = 5 * time.Second
	maxOllamaShowPerTick = 8
	ollamaShowRefreshTTL = 10 * time.Minute
	ollamaShowRetryTTL   = 1 * time.Minute
)

func runtimeEndpointPath(upType string) string {
	switch upType {
	case "omlx":
		return "/v1/models/status"
	case "ollama":
		return "/api/ps"
	case "lmstudio":
		return "/api/v0/models"
	default:
		return ""
	}
}

// StartRuntimePolling launches one independent background ticker per upstream whose type
// supports read-only runtime telemetry (omlx, ollama, lmstudio). Each goroutine polls once
// immediately and then on runtimePollInterval until ctx is canceled.
func (s *Server) StartRuntimePolling(ctx context.Context) {
	for _, target := range s.upstreams {
		if runtimeEndpointPath(target.upType) == "" {
			continue
		}
		go s.runRuntimePollLoop(ctx, target)
	}
}

func (s *Server) runRuntimePollLoop(ctx context.Context, target *upstreamTarget) {
	lastErr := s.pollRuntimeOnce(ctx, target, "")

	ticker := time.NewTicker(runtimePollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			lastErr = s.pollRuntimeOnce(ctx, target, lastErr)
		}
	}
}

func (s *Server) pollRuntimeOnce(ctx context.Context, target *upstreamTarget, lastErr string) string {
	rt, err := pollUpstreamRuntime(ctx, target)
	if ctx.Err() != nil {
		return lastErr
	}
	if err != nil {
		msg := sanitizeTransportError(err).Error()
		if msg != lastErr {
			s.logger.Warn(
				"runtime telemetry poll failed",
				"upstream",
				target.id,
				"type",
				target.upType,
				"error",
				msg,
			)
		}
		s.engine.RecordUpstreamRuntimeError(target.id, msg)

		return msg
	}
	if lastErr != "" {
		s.logger.Info("runtime telemetry poll recovered", "upstream", target.id, "type", target.upType)
	}
	if target.upType == "ollama" {
		s.publishAndEnrichOllamaRuntime(ctx, target, rt)

		return ""
	}
	s.engine.RecordUpstreamRuntime(target.id, rt)

	return ""
}

func pollUpstreamRuntime(ctx context.Context, target *upstreamTarget) (policy.UpstreamRuntime, error) {
	path := runtimeEndpointPath(target.upType)
	if path == "" {
		return policy.UpstreamRuntime{}, nil
	}

	pollCtx, cancel := context.WithTimeout(ctx, runtimePollTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, target.url.String()+path, nil)
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}
	if target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	resp, err := target.httpClient.Do(req)
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return policy.UpstreamRuntime{}, fmt.Errorf("upstream %s returned HTTP %d", path, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		return policy.UpstreamRuntime{}, err
	}

	switch target.upType {
	case "omlx":
		return parseOMLXStatus(body)
	case "ollama":
		return parseOllamaPS(body)
	case "lmstudio":
		return parseLMStudioModels(body)
	default:
		return policy.UpstreamRuntime{}, nil
	}
}

func parseOMLXStatus(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		FinalCeiling       *int64 `json:"final_ceiling"`
		CurrentModelMemory *int64 `json:"current_model_memory"`
		Models             []struct {
			ID         string `json:"id"`
			ModelAlias string `json:"model_alias"`
			Loaded     *bool  `json:"loaded"`
			IsLoading  bool   `json:"is_loading"`
			ActualSize *int64 `json:"actual_size"`
			// The resident size also covers memory which the model needs beside its weights. oMLX decides with it.
			ResidentSize *int64 `json:"resident_estimated_size"`
			Size         *int64 `json:"estimated_size"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode omlx status: %w", err)
	}

	rt := policy.UpstreamRuntime{
		Models: make(map[string]policy.ModelRuntime, len(payload.Models)),
	}
	if payload.CurrentModelMemory != nil && *payload.CurrentModelMemory >= 0 {
		v := *payload.CurrentModelMemory
		rt.MemoryUsedBytes = &v
	}
	if payload.FinalCeiling != nil && *payload.FinalCeiling > 0 {
		v := *payload.FinalCeiling
		rt.MemoryLimitBytes = &v
	}

	for _, m := range payload.Models {
		key := strings.TrimSpace(m.ModelAlias)
		if key == "" {
			key = strings.TrimSpace(m.ID)
		}
		if key == "" {
			continue
		}

		var state policy.ModelLoadState
		switch {
		case m.IsLoading:
			state = policy.ModelStateLoading
		case m.Loaded != nil && *m.Loaded:
			state = policy.ModelStateLoaded
		case m.Loaded != nil && !*m.Loaded:
			state = policy.ModelStateUnloaded
		default:
			continue
		}

		size := m.Size
		if m.ResidentSize != nil && *m.ResidentSize > 0 {
			size = m.ResidentSize
		}
		mr := policy.ModelRuntime{State: state, SizeBytes: size}
		if state == policy.ModelStateLoaded && m.ActualSize != nil && *m.ActualSize > 0 {
			v := *m.ActualSize
			mr.MemoryBytes = &v
		}
		rt.Models[key] = mr
	}

	return rt, nil
}

func parseOllamaPS(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		Models *[]struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			SizeVRAM      *int64 `json:"size_vram"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode ollama ps: %w", err)
	}
	if payload.Models == nil {
		return policy.UpstreamRuntime{}, errors.New("decode ollama ps: missing models array")
	}

	models := *payload.Models
	rt := policy.UpstreamRuntime{
		Models:          make(map[string]policy.ModelRuntime, len(models)),
		DefaultUnloaded: true,
	}

	var totalVRAM int64
	allHaveVRAM := len(models) > 0
	overflow := false
	for _, m := range models {
		key := strings.TrimSpace(m.Name)
		if key == "" {
			key = strings.TrimSpace(m.Model)
		}
		if key == "" {
			allHaveVRAM = false
			continue
		}

		mr := policy.ModelRuntime{State: policy.ModelStateLoaded}
		if m.ContextLength > 0 {
			mr.ContextWindow = m.ContextLength
		}
		if m.SizeVRAM != nil && *m.SizeVRAM >= 0 {
			v := *m.SizeVRAM
			mr.MemoryBytes = &v
			if v > math.MaxInt64-totalVRAM {
				overflow = true
			} else {
				totalVRAM += v
			}
		} else {
			allHaveVRAM = false
		}
		rt.Models[key] = mr
		if short, ok := strings.CutSuffix(key, ":latest"); ok && short != "" {
			if _, exists := rt.Models[short]; !exists {
				rt.Models[short] = mr
			}
		}
	}

	if len(models) == 0 {
		zero := int64(0)
		rt.MemoryUsedBytes = &zero
	} else if allHaveVRAM && !overflow {
		rt.MemoryUsedBytes = &totalVRAM
	}

	return rt, nil
}

func parseLMStudioModels(body []byte) (policy.UpstreamRuntime, error) {
	var payload struct {
		Data []struct {
			ID                  string   `json:"id"`
			State               string   `json:"state"`
			Type                string   `json:"type"`
			Capabilities        []string `json:"capabilities"`
			MaxContextLength    int      `json:"max_context_length"`
			LoadedContextLength int      `json:"loaded_context_length"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.UpstreamRuntime{}, fmt.Errorf("decode lmstudio models: %w", err)
	}

	rt := policy.UpstreamRuntime{
		Models: make(map[string]policy.ModelRuntime, len(payload.Data)),
	}
	for _, m := range payload.Data {
		id := strings.TrimSpace(m.ID)
		if id == "" {
			continue
		}
		var caps config.ModelCapabilities
		if strings.EqualFold(strings.TrimSpace(m.Type), "vlm") {
			caps.Vision = new(true)
		}
		for _, raw := range m.Capabilities {
			switch strings.ToLower(strings.TrimSpace(raw)) {
			case "tool_use", "tools":
				caps.Tools = new(true)
			case "vision":
				caps.Vision = new(true)
			case "reasoning", "thinking":
				caps.Reasoning = new(true)
			}
		}
		mr := policy.ModelRuntime{
			Kind:          config.NormalizeModelKind(m.Type),
			ContextWindow: max(m.LoadedContextLength, 0),
			Capabilities:  caps,
		}
		switch strings.ToLower(strings.TrimSpace(m.State)) {
		case "loaded":
			mr.State = policy.ModelStateLoaded
			rt.Models[id] = mr
		case "not-loaded":
			mr.State = policy.ModelStateUnloaded
			rt.Models[id] = mr
		}
	}

	return rt, nil
}

func (s *Server) publishAndEnrichOllamaRuntime(ctx context.Context, target *upstreamTarget, rt policy.UpstreamRuntime) {
	now := time.Now()
	discovered := s.discoveredModelNames(target.id)
	missing := planOllamaShowFetch(target, discovered, now)

	// Publish live /api/ps residency merged with already-cached metadata immediately so slow /api/show calls never stall updates.
	applyOllamaMeta(target, discovered, &rt)
	s.engine.RecordUpstreamRuntime(target.id, rt)

	if len(missing) == 0 || ctx.Err() != nil {
		return
	}

	if s.fetchMissingOllamaShow(ctx, target, missing, now) && ctx.Err() == nil {
		applyOllamaMeta(target, discovered, &rt)
		s.engine.RecordUpstreamRuntime(target.id, rt)
	}
}

func planOllamaShowFetch(target *upstreamTarget, discovered []string, now time.Time) []string {
	if target.ollamaMeta == nil {
		target.ollamaMeta = make(map[string]ollamaCacheEntry)
	}

	present := make(map[string]struct{}, len(discovered))
	for _, id := range discovered {
		present[id] = struct{}{}
	}
	for id := range target.ollamaMeta {
		if _, ok := present[id]; !ok {
			delete(target.ollamaMeta, id)
		}
	}

	n := len(discovered)
	if n == 0 {
		target.ollamaShowCursor = 0

		return nil
	}
	start := target.ollamaShowCursor % n
	var missing []string
	nextCursor := start
	for offset := range n {
		idx := (start + offset) % n
		id := discovered[idx]
		entry, ok := target.ollamaMeta[id]
		if ok && now.Before(entry.expiresAt) {
			continue
		}
		missing = append(missing, id)
		nextCursor = (idx + 1) % n
		if len(missing) >= maxOllamaShowPerTick {
			break
		}
	}
	target.ollamaShowCursor = nextCursor

	return missing
}

func (s *Server) fetchMissingOllamaShow(
	ctx context.Context,
	target *upstreamTarget,
	missing []string,
	now time.Time,
) bool {
	batchCtx, cancel := context.WithTimeout(ctx, runtimePollTimeout)
	defer cancel()

	updated := false
	for _, id := range missing {
		if batchCtx.Err() != nil {
			if ctx.Err() == nil {
				// Record short retry backoff for unfetched IDs so the next tick advances past stalled models.
				for _, remID := range missing {
					if _, seen := target.ollamaMeta[remID]; !seen || !now.Before(target.ollamaMeta[remID].expiresAt) {
						prev := target.ollamaMeta[remID].meta
						target.ollamaMeta[remID] = ollamaCacheEntry{meta: prev, expiresAt: now.Add(ollamaShowRetryTTL)}
					}
				}
			}

			return updated
		}

		meta, err := fetchOllamaShow(batchCtx, target, id)
		if ctx.Err() != nil {
			return updated
		}
		if err != nil {
			prev := target.ollamaMeta[id].meta
			target.ollamaMeta[id] = ollamaCacheEntry{
				meta:      prev,
				expiresAt: now.Add(ollamaShowRetryTTL),
			}
			s.logger.Debug(
				"ollama /api/show metadata fetch failed",
				"upstream", target.id,
				"model", id,
				"error", sanitizeTransportError(err).Error(),
			)

			continue
		}

		target.ollamaMeta[id] = ollamaCacheEntry{
			meta:      meta,
			expiresAt: now.Add(ollamaShowRefreshTTL),
		}
		updated = true
	}

	return updated
}

func applyOllamaMeta(target *upstreamTarget, discovered []string, rt *policy.UpstreamRuntime) {
	if rt.Models == nil {
		rt.Models = make(map[string]policy.ModelRuntime, len(discovered))
	}
	for _, id := range discovered {
		entry, ok := target.ollamaMeta[id]
		meta := entry.meta
		if !ok || (meta.Kind == "" && meta.ContextWindow <= 0 && !meta.Capabilities.HasAny()) {
			continue
		}
		mr, loaded := rt.Models[id]
		if !loaded {
			rt.Models[id] = policy.ModelRuntime{
				State:         policy.ModelStateUnloaded,
				Kind:          meta.Kind,
				ContextWindow: meta.ContextWindow,
				Capabilities:  meta.Capabilities,
			}

			continue
		}
		if mr.Kind == "" && meta.Kind != "" {
			mr.Kind = meta.Kind
		}
		// Keep live /api/ps context_length over static Modelfile num_ctx when loaded.
		if mr.ContextWindow <= 0 && meta.ContextWindow > 0 {
			mr.ContextWindow = meta.ContextWindow
		}
		mr.Capabilities = mr.Capabilities.MergeDefaults(meta.Capabilities)
		rt.Models[id] = mr
	}
}

func fetchOllamaShow(ctx context.Context, target *upstreamTarget, modelID string) (policy.ModelRuntime, error) {
	reqBody, err := json.Marshal(struct {
		Model string `json:"model"`
	}{Model: modelID})
	if err != nil {
		return policy.ModelRuntime{}, err
	}

	req, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		target.url.String()+"/api/show",
		bytes.NewReader(reqBody),
	)
	if err != nil {
		return policy.ModelRuntime{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if target.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+target.apiKey)
	}

	resp, err := target.httpClient.Do(req)
	if err != nil {
		return policy.ModelRuntime{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return policy.ModelRuntime{}, fmt.Errorf("upstream /api/show returned HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, modelsMaxBodyBytes))
	if err != nil {
		return policy.ModelRuntime{}, err
	}

	return parseOllamaShow(body)
}

func parseOllamaShow(body []byte) (policy.ModelRuntime, error) {
	var payload struct {
		Capabilities []string `json:"capabilities"`
		Parameters   string   `json:"parameters"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return policy.ModelRuntime{}, fmt.Errorf("decode ollama show: %w", err)
	}

	var meta policy.ModelRuntime
	hasEmbedding := false
	hasCompletion := false
	for _, raw := range payload.Capabilities {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "embedding":
			hasEmbedding = true
		case "completion", "chat", "insert":
			hasCompletion = true
		case "tools":
			meta.Capabilities.Tools = new(true)
		case "vision":
			meta.Capabilities.Vision = new(true)
		case "thinking", "reasoning":
			meta.Capabilities.Reasoning = new(true)
		}
	}
	if hasEmbedding && !hasCompletion {
		meta.Kind = string(config.ModelKindEmbedding)
	} else if hasCompletion {
		meta.Kind = string(config.ModelKindChat)
	}

	if n := parseOllamaParametersNumCtx(payload.Parameters); n > 0 {
		meta.ContextWindow = n
	}

	return meta, nil
}

func parseOllamaParametersNumCtx(parameters string) int {
	ctxLen := 0
	for line := range strings.SplitSeq(parameters, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && strings.EqualFold(fields[0], "num_ctx") {
			if n, err := strconv.Atoi(fields[1]); err == nil && n > 0 {
				ctxLen = n
			}
		}
	}

	return ctxLen
}
