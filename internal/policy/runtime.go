package policy

import (
	"cmp"

	"github.com/utkuozdemir/kapi/internal/config"
)

// ModelLoadState reports whether a model is currently resident in upstream memory.
type ModelLoadState string

const (
	ModelStateLoaded   ModelLoadState = "loaded"
	ModelStateLoading  ModelLoadState = "loading"
	ModelStateUnloaded ModelLoadState = "unloaded"
)

// ModelRuntime holds ephemeral per-model runtime telemetry reported by an upstream adapter.
type ModelRuntime struct {
	State         ModelLoadState
	MemoryBytes   *int64
	SizeBytes     *int64 // the memory which the model needs, also when it is not loaded
	Kind          string
	ContextWindow int
	Capabilities  config.ModelCapabilities
}

// UpstreamRuntime holds ephemeral runtime telemetry for one upstream.
// Values are treated as immutable once recorded and never persisted to state.yaml.
type UpstreamRuntime struct {
	MemoryUsedBytes  *int64
	MemoryLimitBytes *int64
	Error            string
	Models           map[string]ModelRuntime // by the name on the upstream when recorded, then by the full name
	DefaultUnloaded  bool
}

// RecordUpstreamRuntime stores the latest successful runtime telemetry snapshot for upstreamID.
func (e *Engine) RecordUpstreamRuntime(upstreamID string, rt UpstreamRuntime) {
	rt.Error = ""
	models := make(map[string]ModelRuntime, len(rt.Models))
	for name, mr := range rt.Models {
		models[config.ModelID(upstreamID, name)] = mr
	}
	rt.Models = models

	e.mu.Lock()
	defer e.mu.Unlock()
	if !hasKey(e.cfg.Upstreams, upstreamID) { // removed while kapi asked it
		return
	}

	e.upstreamRuntime[upstreamID] = rt

	// The queue keeps the last known values, because an upstream can miss a poll while it is busy.
	changed := false
	if rt.MemoryLimitBytes != nil {
		changed = e.memoryLimits[upstreamID] != *rt.MemoryLimitBytes
		e.memoryLimits[upstreamID] = *rt.MemoryLimitBytes
	}
	for id, mr := range rt.Models {
		if size := cmp.Or(positive(mr.SizeBytes), positive(mr.MemoryBytes)); size != 0 && size != e.modelSizes[id] {
			e.modelSizes[id] = size
			changed = true
		}
	}
	if changed {
		e.dispatchLocked(e.upstreamPools[upstreamID], e.now())
	}
}

func positive(n *int64) int64 {
	if n == nil {
		return 0
	}

	return max(*n, 0)
}

// RecordUpstreamRuntimeError replaces upstreamID's runtime snapshot with an error marker,
// dropping stale memory and model residency values immediately.
func (e *Engine) RecordUpstreamRuntimeError(upstreamID, errMsg string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if hasKey(e.cfg.Upstreams, upstreamID) {
		e.upstreamRuntime[upstreamID] = UpstreamRuntime{Error: errMsg}
	}
}

// ClearUpstreamRuntime removes any cached runtime telemetry for upstreamID.
func (e *Engine) ClearUpstreamRuntime(upstreamID string) {
	e.mu.Lock()
	delete(e.upstreamRuntime, upstreamID)
	e.mu.Unlock()
}

// ModelRuntimeState returns whether a model is loaded, or an empty string when unknown.
func (e *Engine) ModelRuntimeState(model string) ModelLoadState {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.modelStateLocked(model)
}

func (e *Engine) modelStateLocked(model string) ModelLoadState {
	mr, _ := e.modelRuntimeLocked(model)

	return mr.State
}

func (e *Engine) modelRuntimeLocked(model string) (ModelRuntime, bool) {
	upstreamID, _ := config.SplitModelID(model)
	rt, ok := e.upstreamRuntime[upstreamID]
	if !ok || rt.Error != "" {
		return ModelRuntime{}, false
	}
	if mr, found := rt.Models[model]; found {
		return mr, true
	}

	if rt.DefaultUnloaded {
		return ModelRuntime{State: ModelStateUnloaded}, true
	}

	return ModelRuntime{}, false
}

func (e *Engine) populateRuntimeLocked(snap *Snapshot) {
	if len(e.upstreamRuntime) == 0 {
		return
	}

	snap.UpstreamRuntime = make(map[string]UpstreamRuntime, len(e.upstreamRuntime))
	for uid, rt := range e.upstreamRuntime {
		// Only aggregate fields are copied; callers read per-model state via snap.ModelRuntime.
		snap.UpstreamRuntime[uid] = UpstreamRuntime{
			MemoryUsedBytes:  rt.MemoryUsedBytes,
			MemoryLimitBytes: rt.MemoryLimitBytes,
			Error:            rt.Error,
			DefaultUnloaded:  rt.DefaultUnloaded,
		}
	}

	snap.ModelRuntime = make(map[string]ModelRuntime, len(snap.DiscoveredModels))
	for _, m := range snap.DiscoveredModels {
		if mr, ok := e.modelRuntimeLocked(m); ok {
			snap.ModelRuntime[m] = mr
			applyRuntimeMetadata(snap, m, mr)
		}
	}
}

func applyRuntimeMetadata(snap *Snapshot, modelID string, mr ModelRuntime) {
	if mr.Kind != "" && snap.ModelKinds[modelID] == "" {
		if snap.ModelKinds == nil {
			snap.ModelKinds = make(map[string]string)
		}
		snap.ModelKinds[modelID] = mr.Kind
	}
	if mr.ContextWindow > 0 && snap.ModelContextWindows[modelID] == 0 {
		if snap.ModelContextWindows == nil {
			snap.ModelContextWindows = make(map[string]int)
		}
		snap.ModelContextWindows[modelID] = mr.ContextWindow
	}
	if mr.Capabilities.HasAny() {
		if snap.ModelCapabilities == nil {
			snap.ModelCapabilities = make(map[string]config.ModelCapabilities)
		}
		snap.ModelCapabilities[modelID] = snap.ModelCapabilities[modelID].MergeDefaults(mr.Capabilities)
	}
}
