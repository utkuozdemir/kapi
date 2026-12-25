package proxy

import (
	"net/http"
	"strings"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/usage"
)

const modelsPath = "/v1/models"

type bodyFormat int

const (
	bodyFormatJSON bodyFormat = iota
	bodyFormatMultipart
)

type routeSpec struct {
	Endpoint          usage.Endpoint
	Kind              activity.Kind
	BodyFormat        bodyFormat
	ExemptConcurrency bool
	ExpectsTokenUsage bool
	AllowStreamSplice bool
}

var inferenceRoutes = map[usage.Endpoint]routeSpec{
	usage.EndpointChatCompletions: {
		Endpoint:          usage.EndpointChatCompletions,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
		AllowStreamSplice: true,
	},
	usage.EndpointResponses: {
		Endpoint:          usage.EndpointResponses,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointCompletions: {
		Endpoint:          usage.EndpointCompletions,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
		AllowStreamSplice: true,
	},
	usage.EndpointEmbeddings: {
		Endpoint:          usage.EndpointEmbeddings,
		Kind:              activity.KindEmbedding,
		BodyFormat:        bodyFormatJSON,
		ExemptConcurrency: true,
	},
	usage.EndpointMessages: {
		Endpoint:          usage.EndpointMessages,
		Kind:              activity.KindChat,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointCountTokens: {
		Endpoint:   usage.EndpointCountTokens,
		Kind:       activity.KindChat,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointAudioTranscriptions: {
		Endpoint:   usage.EndpointAudioTranscriptions,
		Kind:       activity.KindAudio,
		BodyFormat: bodyFormatMultipart,
	},
	usage.EndpointAudioSpeech: {
		Endpoint:   usage.EndpointAudioSpeech,
		Kind:       activity.KindAudio,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointRerank: {
		Endpoint:   usage.EndpointRerank,
		Kind:       activity.KindRerank,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointSystemOne: {
		Endpoint:          usage.EndpointSystemOne,
		Kind:              activity.KindDecision,
		BodyFormat:        bodyFormatJSON,
		ExpectsTokenUsage: true,
	},
	usage.EndpointImagesGenerations: {
		Endpoint:   usage.EndpointImagesGenerations,
		Kind:       activity.KindImage,
		BodyFormat: bodyFormatJSON,
	},
	usage.EndpointImagesEdits: {
		Endpoint:   usage.EndpointImagesEdits,
		Kind:       activity.KindImage,
		BodyFormat: bodyFormatMultipart,
	},
}

func lookupInferenceRoute(method, path string) (routeSpec, bool) {
	if method != http.MethodPost {
		return routeSpec{}, false
	}

	spec, ok := inferenceRoutes[usage.Endpoint(path)]

	return spec, ok
}

func isAllowedRoute(method, path string) bool {
	if method == http.MethodGet && (path == modelsPath || path == "/v1/kapi/status" ||
		strings.HasPrefix(path, modelsPath+"/") && path != modelsPath+"/") {
		return true
	}

	_, ok := lookupInferenceRoute(method, path)

	return ok
}

// canonicalProxyPath removes the optional /openai prefix.
func canonicalProxyPath(path string) string {
	after, ok := strings.CutPrefix(path, "/openai")
	switch {
	case !ok:
		return path
	case after == "":
		return "/"
	case after == "/v1" || strings.HasPrefix(after, "/v1/"):
		return after
	default:
		return "/v1" + after
	}
}

func isAnthropicPath(path string) bool {
	messages := string(usage.EndpointMessages)

	return path == messages || strings.HasPrefix(path, messages+"/")
}
