// Package demo simulates a few shared AI servers with their users for the --demo mode.
//
// The history and the live requests come from the same sessions (see session.go), and the live requests go through the
// real proxy, so every screen shows the same story.
package demo

import (
	"strings"
	"time"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

const gib = int64(1 << 30) // 1 GiB

const (
	fiveHourLimit = 45 * time.Minute
	weeklyLimit   = 6 * time.Hour

	// ActivityCapacity is the number of requests which the demo keeps in memory.
	ActivityCapacity = 30_000

	chatUpstream     = "mac_studio"
	imageUpstream    = "images" // shares the pool of chatUpstream
	sparkUpstream    = "dgx_spark"
	providerUpstream = "openrouter"
	keyPrefix        = "kapi_demo_"
)

const (
	nemoChonk  = "NemoChonk-Nano-95B-A7B-Preview-oQ4e-mtp"
	qwen4      = "Qwen4-35B-A3B-oQ8e-mtp"
	glimmer    = "Muse-Glimmer-1.5-30B-QAD-INT4-MLX-4bit"
	inkling    = "Inkling-2-Mini-oQ4e-mtp"
	dory       = "Nemotron-Labs-Dory2.0-4B-MLX-8bit"
	chatterbox = "chatterbox-multilingual-v3"
	whisper    = "whisper-large-v3-asr-fp16"
	paddleOCR  = "PaddleOCR-VL-1.8-bf16"
	embedding  = "Qwen3-Embedding-0.6B-8bit"
	reranker   = "Qwen3-Reranker-0.6B-4bit"
	decision   = "d3-oQ8e"
	flux       = "flux3-klein"

	gptOSS   = "gpt-oss:120b"
	nemotron = "nemotron-3-super:120b"

	sonnet       = "anthropic/claude-sonnet-5.6"
	mistralFlash = "mistralai/mistral-5-flash"
)

// memoryLimits contains the memory of the simulated servers which load and unload their models.
var memoryLimits = map[string]int64{
	chatUpstream:  104 * gib,
	sparkUpstream: 119 * gib,
}

// model represents one model of the simulated servers. The speeds are close to what such a computer reaches.
type model struct {
	id            string
	on            string // the upstream, chatUpstream when empty
	url           string
	kind          activity.Kind
	apiType       string
	memory        int64 // 0 when the upstream does not report it
	contextWindow int
	outputTPS     float64
	promptTPS     float64
	seconds       float64 // usual duration of a request which has no output tokens
	loadedAtStart bool
	tags          []string
	scores        config.ModelScores
}

const huggingFace = "https://huggingface.co/"

const scoreSource = "AA v5.1 (II / FrontierCode / HLE-D, base)"

var models = []model{
	{
		id: nemoChonk, url: huggingFace + "mlx-community/" + nemoChonk, kind: activity.KindChat, apiType: "vlm",
		memory: 372 * gib / 10, contextWindow: 262144, outputTPS: 118, promptTPS: 2600, loadedAtStart: true,
		tags: []string{"coding", "agents"},
		scores: config.ModelScores{
			Overall: new(33), Coding: new(28), General: new(25), Source: scoreSource,
			URL: "https://artificialanalysis.ai/models/mistral-5-0-nano",
		},
	},
	{
		id: qwen4, url: huggingFace + "mlx-community/" + qwen4, kind: activity.KindChat, apiType: "vlm",
		memory: 602 * gib / 10, contextWindow: 262144, outputTPS: 64, promptTPS: 1900,
		tags: []string{"general"},
		scores: config.ModelScores{
			Overall: new(24), Coding: new(16), General: new(11), Source: scoreSource,
			URL: "https://artificialanalysis.ai/models/qwen4-35b-a3b",
		},
	},
	{
		id: glimmer, url: huggingFace + "seudonym/" + glimmer, kind: activity.KindChat, apiType: "vlm",
		memory: 179 * gib / 10, contextWindow: 262144, outputTPS: 92, promptTPS: 1500,
		tags: []string{"coding", "general"},
		scores: config.ModelScores{
			Overall: new(31), Coding: new(26), General: new(25), Source: scoreSource,
			URL: "https://artificialanalysis.ai/models/muse-glimmer-1-5",
		},
	},
	{
		id: inkling, url: huggingFace + "mlx-community/" + inkling, kind: activity.KindChat, apiType: "vlm",
		memory: 172 * gib / 10, contextWindow: 262144, outputTPS: 131, promptTPS: 2900, loadedAtStart: true,
		tags: []string{"fast"},
		scores: config.ModelScores{
			Overall: new(19), Coding: new(15), General: new(15), Source: scoreSource,
			URL: "https://artificialanalysis.ai/models/inkling-2-mini",
		},
	},
	{
		id: dory, url: huggingFace + "netprojects/" + dory, kind: activity.KindChat, apiType: "llm",
		memory: 43 * gib / 10, contextWindow: 262144, outputTPS: 41, promptTPS: 2700, loadedAtStart: true,
		tags: []string{"small"},
	},
	{
		id:            chatterbox,
		url:           huggingFace + "mlx-community/" + chatterbox,
		kind:          activity.KindAudio,
		apiType:       "audio_tts",
		memory:        34 * gib / 10,
		seconds:       2.4,
		loadedAtStart: true,
		tags:          []string{"tts"},
	},
	{
		id: whisper, url: huggingFace + "mlx-community/" + whisper, kind: activity.KindAudio, apiType: "audio_stt",
		memory: 22 * gib / 10, seconds: 0.9, loadedAtStart: true, tags: []string{"stt"},
	},
	{
		id: paddleOCR, url: huggingFace + "mlx-community/" + paddleOCR, kind: activity.KindChat, apiType: "vlm",
		memory: 18 * gib / 10, contextWindow: 131072, outputTPS: 175, promptTPS: 3800, loadedAtStart: true,
		tags: []string{"ocr", "vision"},
	},
	{
		id:            embedding,
		url:           huggingFace + "mlx-community/" + embedding,
		kind:          activity.KindEmbedding,
		apiType:       "embedding",
		memory:        6 * gib / 10,
		contextWindow: 32768,
		promptTPS:     9000,
		tags:          []string{"search"},
	},
	{
		id: reranker, url: huggingFace + "mlx-community/" + reranker, kind: activity.KindRerank, apiType: "reranker",
		memory: 4 * gib / 10, contextWindow: 32768, promptTPS: 7000, tags: []string{"search"},
	},
	{
		id: decision, url: huggingFace + "Jundot/" + decision, kind: activity.KindDecision, apiType: "decision",
		memory: 9 * gib / 10, promptTPS: 5000,
	},
	{
		id: flux, on: imageUpstream, url: huggingFace + "black-forest-labs/flux-3-image-klein",
		kind: activity.KindImage, apiType: "image", seconds: 13,
	},
	{
		id: gptOSS, on: sparkUpstream, url: "https://ollama.com/library/gpt-oss",
		kind: activity.KindChat, apiType: "llm",
		memory: 61 * gib, contextWindow: 131072, outputTPS: 41, promptTPS: 1170, loadedAtStart: true,
		tags: []string{"general"},
	},
	{
		id: nemotron, on: sparkUpstream, url: "https://ollama.com/library/nemotron-3-super",
		kind: activity.KindChat, apiType: "llm",
		memory: 81 * gib, contextWindow: 262144, outputTPS: 19, promptTPS: 1000,
		tags: []string{"agents"},
	},
	{
		id: sonnet, on: providerUpstream, kind: activity.KindChat, apiType: "vlm",
		contextWindow: 1_000_000, outputTPS: 70, promptTPS: 20_000, tags: []string{"coding"},
	},
	{
		id: mistralFlash, on: providerUpstream, kind: activity.KindChat, apiType: "llm",
		contextWindow: 1_048_576, outputTPS: 150, promptTPS: 20_000, tags: []string{"general"},
	},
}

func (m model) upstream() string {
	if m.on == "" {
		return chatUpstream
	}

	return m.on
}

func (m model) fullName() string {
	return config.ModelID(m.upstream(), m.id)
}

func modelByID(id string) model {
	for _, m := range models {
		if m.id == id {
			return m
		}
	}

	return model{id: id, outputTPS: 60, promptTPS: 2000}
}

// user represents one user of the simulated server.
type user struct {
	id   string
	name string
	role config.Role

	// The part of the two budgets which is used when the demo starts.
	fiveHourUsage float64
	weeklyUsage   float64

	daysAway int // no requests in the last days

	firstHour, lastHour int // when the user is usually active

	habits []habit
}

// habit represents a kind of work which a user does with one of their clients.
type habit struct {
	kind     sessionKind
	client   string
	model    string
	endpoint string
	weight   float64
}

const (
	chatCompletions = "/v1/chat/completions"
	messages        = "/v1/messages"
	responses       = "/v1/responses"
)

var users = []user{
	{
		id: "alice", name: "Alice", role: config.RoleAdmin, fiveHourUsage: 0.62, weeklyUsage: 0.81,
		firstHour: 9, lastHour: 23,
		habits: []habit{
			{codingSession, "alice_opencode", nemoChonk, chatCompletions, 0.6},
			{codingSession, "alice_opencode", sonnet, chatCompletions, 0.2},
			{chatSession, "alice_open_webui", glimmer, chatCompletions, 0.2},
		},
	},
	{
		id: "bob", name: "Bob", role: config.RoleMember, fiveHourUsage: 0.31, weeklyUsage: 0.43,
		firstHour: 17, lastHour: 24,
		habits: []habit{
			{chatSession, "bob_open_webui", qwen4, chatCompletions, 0.6},
			{codingSession, "bob_claude_code", qwen4, messages, 0.4},
		},
	},
	{
		id: "carol", name: "Carol", role: config.RoleMember, fiveHourUsage: 1.01, weeklyUsage: 0.77,
		firstHour: 8, lastHour: 19,
		habits: []habit{
			{codingSession, "carol_codex", nemoChonk, responses, 0.8},
			{chatSession, "carol_open_webui", mistralFlash, chatCompletions, 0.2},
		},
	},
	{
		id: "david", name: "David", role: config.RoleMember, fiveHourUsage: 0.38, weeklyUsage: 0.58,
		firstHour: 10, lastHour: 22,
		habits: []habit{
			{codingSession, "david_cline", inkling, chatCompletions, 0.7},
			{chatSession, "david_open_webui", nemotron, chatCompletions, 0.2},
			{imageSession, "david_open_webui", flux, "/v1/images/generations", 0.1},
		},
	},
	{
		id: "elena", name: "Elena", role: config.RoleMember, fiveHourUsage: 0.07, weeklyUsage: 0.09,
		firstHour: 7, lastHour: 23,
		habits: []habit{
			{voiceSession, "elena_home_assistant", dory, chatCompletions, 0.7},
			{chatSession, "elena_open_webui", gptOSS, chatCompletions, 0.3},
		},
	},
	{
		id: "frank", name: "Frank", role: config.RoleMember, fiveHourUsage: 0.19, weeklyUsage: 0.26,
		firstHour: 6, lastHour: 22,
		habits: []habit{
			{documentSession, "frank_paperless", paddleOCR, chatCompletions, 0.6},
			{chatSession, "frank_n8n", gptOSS, chatCompletions, 0.4},
		},
	},
	{
		id: "grace", name: "Grace", role: config.RoleMember, weeklyUsage: 0.12, daysAway: 3,
		firstHour: 18, lastHour: 23,
		habits: []habit{
			{chatSession, "grace_open_webui", qwen4, chatCompletions, 1},
		},
	},
}

func (u user) clients() []string {
	var ids []string
	seen := map[string]bool{}
	for _, h := range u.habits {
		if !seen[h.client] {
			seen[h.client] = true
			ids = append(ids, h.client)
		}
	}

	return ids
}

// BuildConfig returns the config of the demo. Of the objects, it contains only the provider, because the others can be
// changed in the UI, see BuildState. A provider with another address than its own can only come from a config file.
func BuildConfig(proxyListen, adminListen string, servers *Servers) config.Config {
	cfg := config.Default()
	cfg.ProxyListen = proxyListen
	cfg.AdminListen = adminListen
	cfg.StateFile = ""
	cfg.Storage = config.StorageConfig{Path: ":memory:", Retention: historyDays * 24 * time.Hour}
	cfg.Policy.MaxUserAPIKeys = 5
	cfg.MCP.Role = config.MCPRoleAdmin
	cfg.Upstreams = map[string]config.UpstreamConfig{
		providerUpstream: {
			Name: "OpenRouter", Type: "openrouter", URL: servers.Provider.URL, APIKey: "demo",
			DefaultMemberAccess: config.MemberAccessDeny,
		},
	}

	proxyAddr := proxyListen
	if strings.HasPrefix(proxyAddr, ":") {
		proxyAddr = "127.0.0.1" + proxyAddr
	}
	cfg.UI.ProxyURL = "http://" + proxyAddr + "/v1"

	return cfg
}

// announcements returns what Alice has written for the other users.
func announcements(now time.Time) map[string]policy.Announcement {
	saturday := now.AddDate(0, 0, 2) // at least two days away, so that it never ends while somebody looks at it
	for saturday.Weekday() != time.Saturday {
		saturday = saturday.AddDate(0, 0, 1)
	}
	end := time.Date(saturday.Year(), saturday.Month(), saturday.Day(), 12, 0, 0, 0, now.Location())

	return map[string]policy.Announcement{
		"large_models": {
			Title:     "Large models on the Mac Studio take turns",
			CreatedAt: now.Add(-2 * time.Hour),
			Text: "NemoChonk and Qwen4 do not fit into memory **together**, so your requests can wait a moment.\n" +
				"### What to use instead\n" +
				"- `" + modelByID(inkling).fullName() + "` for *short* questions\n" +
				"- `" + modelByID(gptOSS).fullName() + "` for longer tasks, it runs on another machine\n\n" +
				"[Connect](/connect) has the config for your tools.",
		},
		"maintenance": {
			Title:     "Maintenance on Saturday",
			CreatedAt: now.Add(-26 * time.Hour),
			Until:     &end,
			Text: "The Mac Studio gets an update on **Saturday from 10:00 to 12:00**. If you have a long task:\n" +
				"1. Let it finish *before* 10:00\n" +
				"2. Or use a model on `" + sparkUpstream + "`, which keeps working",
		},
		"openrouter": {
			Title:     "You can use a model of OpenRouter",
			CreatedAt: now.Add(-5 * 24 * time.Hour),
			Text: "`" + modelByID(mistralFlash).fullName() + "` is on for everyone. " +
				"It runs on the internet, so do not send private documents to it.",
		},
		"nemotron": {
			Title:     "New on the DGX Spark: Nemotron 3 Super",
			CreatedAt: now.Add(-13 * 24 * time.Hour),
			Text:      "Try `" + modelByID(nemotron).fullName() + "` for agents which work for a long time.",
		},
	}
}

// BuildState returns the objects of the demo which can be changed in the UI. The passed simulated servers are the
// upstreams.
func BuildState(servers *Servers, now time.Time) policy.PersistedState {
	st := policy.PersistedState{
		Upstreams: map[string]config.UpstreamConfig{
			chatUpstream: {
				Name: "Mac Studio", Type: "omlx", URL: servers.Chat.URL, DefaultMemberAccess: config.MemberAccessAllow,
			},
			imageUpstream: {
				Name:                "Image server",
				Type:                "generic",
				URL:                 servers.Images.URL,
				Pool:                chatUpstream,
				DefaultModelKind:    string(activity.KindImage),
				DefaultMemberAccess: config.MemberAccessAllow,
			},
			sparkUpstream: {
				Name:                "DGX Spark",
				Type:                "ollama",
				URL:                 servers.Spark.URL,
				DefaultMemberAccess: config.MemberAccessAllow,
			},
		},
		DefaultUpstreams: []string{chatUpstream, imageUpstream, sparkUpstream},
		Pools: map[string]config.PoolConfig{
			chatUpstream: {Name: "Mac Studio", MaxConcurrentRequests: 8},
			sparkUpstream: {
				Name:                  "DGX Spark",
				MaxConcurrentRequests: 4,
				Memory:                config.ByteSize(memoryLimits[sparkUpstream]),
			},
		},
		Budgets: map[string]config.BudgetConfig{
			"session": {Window: 5 * time.Hour, MaxActiveTime: fiveHourLimit},
			"weekly":  {Window: 7 * 24 * time.Hour, MaxActiveTime: weeklyLimit},
		},
		RuntimeUsers:   map[string]policy.RuntimeUser{},
		RuntimeClients: map[string]policy.RuntimeClient{},
		Models:         map[string]config.ModelConfig{},
		Announcements:  announcements(now),
	}

	added := now.Add(-historyDays * 24 * time.Hour)
	for _, u := range users {
		st.RuntimeUsers[u.id] = policy.RuntimeUser{Name: u.name, Role: u.role, CreatedAt: added}
		for _, id := range u.clients() {
			name := strings.ReplaceAll(strings.TrimPrefix(id, u.id+"_"), "_", " ")
			st.RuntimeClients[id] = policy.NewRuntimeClient(u.id, name, keyPrefix+id, added)
		}
	}

	for _, m := range models {
		mc := config.ModelConfig{
			URL:    m.url,
			Kind:   string(m.kind),
			Tags:   m.tags,
			Scores: m.scores,
			Memory: config.ByteSize(m.memory),
		}
		if m.scores.Overall != nil || m.id == dory {
			mc.MaxOutputTokens = new(32768)
			mc.Capabilities = config.ModelCapabilities{
				Tools: new(true), Reasoning: new(true), Vision: new(m.apiType == "vlm"),
			}
		}
		st.Models[m.fullName()] = mc
	}

	return st
}

// Seed fills the store with the request history and sets the access of the demo users.
func Seed(store *activity.Store, engine *policy.Engine, now time.Time) error {
	discovered := make([]policy.DiscoveredModel, 0, len(models))
	for _, m := range models {
		discovered = append(discovered, policy.DiscoveredModel{
			ID: m.fullName(), Kind: string(m.kind), ContextWindow: m.contextWindow,
		})
	}
	engine.UpdateDiscoveredModelsWithMeta(discovered)

	if err := engine.SetModelMemberEnabled(modelByID(decision).fullName(), false); err != nil {
		return err
	}
	if err := engine.SetModelMemberEnabled(modelByID(mistralFlash).fullName(), true); err != nil {
		return err
	}
	if err := engine.SetUserModelAccessBatch([]policy.UserModelAccessRule{
		{User: "frank", Model: modelByID(decision).fullName(), Access: policy.ModelAccessAllow},
		{User: "elena", Model: modelByID(qwen4).fullName(), Access: policy.ModelAccessDeny},
	}); err != nil {
		return err
	}
	if err := engine.SetAccessLevel(chatUpstream, "david", policy.AccessLevelHigh, 2*time.Hour); err != nil {
		return err
	}
	if err := engine.SetAccessLevel(chatUpstream, "frank", policy.AccessLevelLow, 0); err != nil {
		return err
	}
	if err := engine.SetAccessLevel(sparkUpstream, "elena", policy.AccessLevelTop, time.Hour); err != nil {
		return err
	}
	if err := engine.SetUserPauseWithReason("grace", 4*24*time.Hour, "", "On vacation"); err != nil {
		return err
	}

	for i, rec := range history(now) {
		store.Record(rec)
		if (i+1)%250 == 0 {
			store.Flush()
		}
	}
	store.Flush()

	return nil
}
