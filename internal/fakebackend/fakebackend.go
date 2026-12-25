// Package fakebackend provides reusable in-process simulated OpenAI-compatible
// upstream servers for unit tests, integration tests, and demo mode.
package fakebackend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
)

// Model describes one model served by a fake backend.
type Model struct {
	ID          string
	Alias       string
	ModelType   string
	MaxModelLen int
	LoadState   string // "loaded", "loading", or "unloaded"
	MemoryBytes int64
}

// Config configures a new fake backend server.
type Config struct {
	Type             string // "omlx", "ollama", "lmstudio", "llamacpp", "openrouter", or "generic"
	APIKey           string
	MemoryUsedBytes  int64
	MemoryLimitBytes int64
	Models           []Model
	Inference        http.Handler // answers all POST /v1/ requests when set
}

// Server wraps an httptest.Server with mutable backend state.
type Server struct {
	HTTP *httptest.Server
	URL  string

	mu               sync.Mutex
	upType           string
	apiKey           string
	memoryUsedBytes  int64
	memoryLimitBytes int64
	statusErrorCode  int
	models           []Model
}

// New starts an in-process simulated upstream matching cfg.Type.
func New(cfg Config) *Server {
	models := make([]Model, len(cfg.Models))
	copy(models, cfg.Models)

	s := &Server{
		upType:           strings.ToLower(strings.TrimSpace(cfg.Type)),
		apiKey:           strings.TrimSpace(cfg.APIKey),
		memoryUsedBytes:  cfg.MemoryUsedBytes,
		memoryLimitBytes: cfg.MemoryLimitBytes,
		models:           models,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/models", s.handleListModels)
	if s.upType == "openrouter" {
		mux.HandleFunc("GET /v1/models/user", s.handleListModels)
	}
	mux.HandleFunc("GET /v1/models/status", s.handleOMLXStatus)
	mux.HandleFunc("GET /api/ps", s.handleOllamaPS)
	mux.HandleFunc("GET /api/v0/models", s.handleLMStudioModels)
	if cfg.Inference != nil {
		mux.Handle("POST /v1/", cfg.Inference)
	} else {
		handleStaticInference(mux)
	}

	s.HTTP = httptest.NewServer(mux)
	s.URL = s.HTTP.URL

	return s
}

func handleStaticInference(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(
			`{"id":"chatcmpl-demo","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"Demo response from kapi."}}],"usage":{"prompt_tokens":120,"completion_tokens":24,"total_tokens":144}}`,
		))
	})
	mux.HandleFunc("POST /v1/embeddings", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(
			`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],"usage":{"prompt_tokens":42,"total_tokens":42}}`,
		))
	})
	mux.HandleFunc("POST /v1/images/generations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"created":1,"data":[{"revised_prompt":"demo image"}]}`))
	})
}

// Close shuts down the underlying HTTP test server.
func (s *Server) Close() {
	if s != nil && s.HTTP != nil {
		s.HTTP.Close()
	}
}

// SetModelState updates a model's load state and memory footprint by ID or alias.
func (s *Server) SetModelState(id, loadState string, memoryBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.models {
		if s.models[i].ID == id || (s.models[i].Alias != "" && s.models[i].Alias == id) {
			s.models[i].LoadState = loadState
			s.models[i].MemoryBytes = memoryBytes

			return
		}
	}
}

// SetMemory updates the aggregate memory used and limit reported by the fake backend.
func (s *Server) SetMemory(usedBytes, limitBytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.memoryUsedBytes = usedBytes
	s.memoryLimitBytes = limitBytes
}

// SetStatusError forces native status endpoints to respond with code when non-zero.
func (s *Server) SetStatusError(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.statusErrorCode = code
}

func (s *Server) checkAuth(w http.ResponseWriter, r *http.Request) bool {
	s.mu.Lock()
	key := s.apiKey
	s.mu.Unlock()

	if key == "" {
		return true
	}
	if r.Header.Get("Authorization") != "Bearer "+key {
		http.Error(w, `{"detail":"API key required"}`, http.StatusUnauthorized)

		return false
	}

	return true
}

func (s *Server) handleListModels(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}

	s.mu.Lock()
	upType := s.upType
	models := make([]Model, len(s.models))
	copy(models, s.models)
	s.mu.Unlock()

	type statusObj struct {
		Value string `json:"value"`
	}
	type modelEntry struct {
		ID          string     `json:"id"`
		Object      string     `json:"object"`
		ModelType   string     `json:"model_type,omitempty"`
		MaxModelLen int        `json:"max_model_len,omitempty"`
		Status      *statusObj `json:"status,omitempty"`
	}

	data := make([]modelEntry, 0, len(models))
	for _, m := range models {
		displayID := m.ID
		if upType == "omlx" && m.Alias != "" {
			displayID = m.Alias
		}
		entry := modelEntry{
			ID:          displayID,
			Object:      "model",
			ModelType:   m.ModelType,
			MaxModelLen: m.MaxModelLen,
		}
		if upType == "llamacpp" && m.LoadState != "" {
			entry.Status = &statusObj{Value: m.LoadState}
		}
		data = append(data, entry)
	}

	writeJSON(w, struct {
		Object string       `json:"object"`
		Data   []modelEntry `json:"data"`
	}{
		Object: "list",
		Data:   data,
	})
}

func (s *Server) handleOMLXStatus(w http.ResponseWriter, r *http.Request) {
	if !s.checkAuth(w, r) {
		return
	}

	s.mu.Lock()
	upType := s.upType
	errCode := s.statusErrorCode
	used := s.memoryUsedBytes
	limit := s.memoryLimitBytes
	models := make([]Model, len(s.models))
	copy(models, s.models)
	s.mu.Unlock()

	if upType != "omlx" {
		http.NotFound(w, r)

		return
	}
	if errCode != 0 {
		http.Error(w, `{"detail":"simulated status error"}`, errCode)

		return
	}

	type omlxModel struct {
		ID         string `json:"id"`
		ModelAlias string `json:"model_alias,omitempty"`
		Loaded     bool   `json:"loaded"`
		IsLoading  bool   `json:"is_loading"`
		ActualSize int64  `json:"actual_size"`
	}

	out := make([]omlxModel, 0, len(models))
	loadedCount := 0
	for _, m := range models {
		loaded := m.LoadState == "loaded"
		loading := m.LoadState == "loading"
		if loaded {
			loadedCount++
		}
		out = append(out, omlxModel{
			ID:         m.ID,
			ModelAlias: m.Alias,
			Loaded:     loaded,
			IsLoading:  loading,
			ActualSize: m.MemoryBytes,
		})
	}

	writeJSON(w, struct {
		FinalCeiling       int64       `json:"final_ceiling"`
		CurrentModelMemory int64       `json:"current_model_memory"`
		ModelCount         int         `json:"model_count"`
		LoadedCount        int         `json:"loaded_count"`
		Models             []omlxModel `json:"models"`
	}{
		FinalCeiling:       limit,
		CurrentModelMemory: used,
		ModelCount:         len(models),
		LoadedCount:        loadedCount,
		Models:             out,
	})
}

func (s *Server) handleOllamaPS(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	upType := s.upType
	errCode := s.statusErrorCode
	models := make([]Model, len(s.models))
	copy(models, s.models)
	s.mu.Unlock()

	if upType != "ollama" {
		w.WriteHeader(http.StatusNotFound)

		return
	}
	if errCode != 0 {
		w.WriteHeader(errCode)

		return
	}

	type ollamaModel struct {
		Name     string `json:"name"`
		Model    string `json:"model"`
		Size     int64  `json:"size"`
		SizeVRAM int64  `json:"size_vram"`
	}

	out := make([]ollamaModel, 0)
	for _, m := range models {
		if m.LoadState != "loaded" {
			continue
		}
		out = append(out, ollamaModel{
			Name:     m.ID,
			Model:    m.ID,
			Size:     m.MemoryBytes,
			SizeVRAM: m.MemoryBytes,
		})
	}

	writeJSON(w, struct {
		Models []ollamaModel `json:"models"`
	}{Models: out})
}

func (s *Server) handleLMStudioModels(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	upType := s.upType
	errCode := s.statusErrorCode
	models := make([]Model, len(s.models))
	copy(models, s.models)
	s.mu.Unlock()

	if upType != "lmstudio" {
		http.NotFound(w, r)

		return
	}
	if errCode != 0 {
		http.Error(w, `{"error":"simulated status error"}`, errCode)

		return
	}

	type lmsModel struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}

	out := make([]lmsModel, 0, len(models))
	for _, m := range models {
		state := "not-loaded"
		if m.LoadState == "loaded" {
			state = "loaded"
		}
		out = append(out, lmsModel{ID: m.ID, State: state})
	}

	writeJSON(w, struct {
		Object string     `json:"object"`
		Data   []lmsModel `json:"data"`
	}{Object: "list", Data: out})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}
