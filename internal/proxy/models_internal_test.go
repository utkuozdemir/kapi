package proxy

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
)

func TestPublicModelItem(t *testing.T) {
	yes, no := true, false

	for _, tt := range []struct {
		name      string
		raw       string
		meta      policy.ModelMetadata
		kindIsSet bool
		want      string
	}{
		{
			name: "nothing known",
			raw:  `{"id":"m","owned_by":"x"}`,
			want: `{"id":"m","owned_by":"x"}`,
		},
		{
			name: "the name of the upstream is replaced",
			raw:  `{"id":"org/m:latest"}`,
			want: `{"id":"m"}`,
		},
		{
			name: "everything known",
			raw:  `{"id":"m"}`,
			meta: policy.ModelMetadata{
				Kind: "chat", ContextWindow: 4096, MaxOutputTokens: 1024,
				Capabilities: config.ModelCapabilities{Tools: &yes, Reasoning: &yes, Vision: &yes},
			},
			want: `{"id":"m","context_length":4096,"top_provider":{"max_completion_tokens":1024},
				"architecture":{"input_modalities":["text","image"],"output_modalities":["text"]},
				"supported_parameters":["tools","reasoning"]}`,
		},
		{
			name: "limits of the upstream are replaced, other fields stay",
			raw: `{"id":"m","max_model_len":9000,"context_window":9000,"max_input_tokens":9000,"max_output_tokens":9000,
				"meta":{"n_ctx":9000,"n_ctx_train":32768},"top_provider":{"is_moderated":false}}`,
			meta: policy.ModelMetadata{ContextWindow: 4096, MaxOutputTokens: 1024},
			want: `{"id":"m","context_length":4096,"max_model_len":4096,"context_window":4096,"max_input_tokens":4096,
				"max_output_tokens":1024,"meta":{"n_ctx":4096,"n_ctx_train":32768},
				"top_provider":{"is_moderated":false,"max_completion_tokens":1024}}`,
		},
		{
			name: "limits of Anthropic, paths of OpenRouter",
			raw:  `{"id":"m","max_tokens":9000,"endpoints":["/api/v1/messages"],"links":{"details":"/api/v1/models/m"}}`,
			meta: policy.ModelMetadata{MaxOutputTokens: 1024},
			want: `{"id":"m","max_tokens":1024,"top_provider":{"max_completion_tokens":1024}}`,
		},
		{
			name: "a smaller input limit stays",
			raw:  `{"id":"m","max_input_tokens":1000}`,
			meta: policy.ModelMetadata{ContextWindow: 4096},
			want: `{"id":"m","context_length":4096,"max_input_tokens":1000}`,
		},
		{
			name: "unexpected types are replaced or removed",
			raw: `{"id":"m","context_length":"8192","architecture":"llama","top_provider":[],"meta":"raw",
				"supported_parameters":"tools"}`,
			meta: policy.ModelMetadata{Kind: "chat", ContextWindow: 4096},
			want: `{"id":"m","context_length":4096,"architecture":{"output_modalities":["text"]},"meta":"raw"}`,
		},
		{
			name: "invalid limits are removed when the real ones are unknown",
			raw: `{"id":"m","architecture":"llama","meta":"raw","context_length":"8192","max_input_tokens":-1,
				"max_output_tokens":[],"top_provider":{"max_completion_tokens":"1","x":1}}`,
			want: `{"id":"m","meta":"raw","top_provider":{"x":1}}`,
		},
		{
			name:      "a configured kind keeps the additional outputs of the upstream",
			raw:       `{"id":"m","architecture":{"output_modalities":["text","audio"]}}`,
			meta:      policy.ModelMetadata{Kind: "chat"},
			kindIsSet: true,
			want:      `{"id":"m","architecture":{"output_modalities":["text","audio"]}}`,
		},
		{
			name: "known flags change the lists of the upstream",
			raw: `{"id":"m","architecture":{"tokenizer":"x","input_modalities":["text","image"],"output_modalities":["text"]},
				"supported_parameters":["temperature","tools"]}`,
			meta: policy.ModelMetadata{
				Kind:         "chat",
				Capabilities: config.ModelCapabilities{Tools: &no, Reasoning: &yes, Vision: &no},
			},
			want: `{"id":"m","architecture":{"tokenizer":"x","input_modalities":["text"],"output_modalities":["text"]},
				"supported_parameters":["temperature","reasoning"]}`,
		},
		{
			name: "unknown tool support creates no list",
			raw:  `{"id":"m"}`,
			meta: policy.ModelMetadata{Capabilities: config.ModelCapabilities{Reasoning: &yes}},
			want: `{"id":"m"}`,
		},
		{
			name:      "a configured kind replaces the output of the upstream",
			raw:       `{"id":"m","architecture":{"output_modalities":["text"]}}`,
			meta:      policy.ModelMetadata{Kind: "embedding"},
			kindIsSet: true,
			want:      `{"id":"m","architecture":{"output_modalities":["embeddings"]}}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := map[string]any{"object": "model", "created": 0, "owned_by": "kapi"} // when the upstream has none
			require.NoError(t, json.Unmarshal([]byte(tt.want), &want))
			require.JSONEq(t, string(jsonOf(want)),
				string(publicModelItem(json.RawMessage(tt.raw), "m", tt.meta, tt.kindIsSet)))
		})
	}
}

func FuzzPublicModelItem(f *testing.F) {
	f.Add(
		[]byte(`{"id":"m","context_length":"1","architecture":"llama","supported_parameters":[1]}`),
		"chat",
		4096,
		true,
	)
	f.Add([]byte(`{"id":"m","meta":{"n_ctx":1},"top_provider":null,"max_input_tokens":1e400}`), "image", 0, false)
	f.Add([]byte(`null`), "", -1, true)
	f.Fuzz(func(t *testing.T, raw []byte, kind string, limit int, flag bool) {
		if !json.Valid(raw) {
			return
		}
		meta := policy.ModelMetadata{
			Kind: kind, ContextWindow: limit, MaxOutputTokens: limit,
			Capabilities: config.ModelCapabilities{Tools: &flag, Reasoning: &flag, Vision: &flag},
		}
		out := publicModelItem(raw, "m", meta, flag)
		require.True(t, json.Valid(out))

		var item map[string]json.RawMessage
		if json.Unmarshal(raw, &item) != nil || item == nil {
			return
		}
		// Clients compare the names exactly, but encoding/json also accepts "Context_Length" for a struct field.
		var got map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out, &got))
		check := func(obj map[string]json.RawMessage, key string, want any) {
			if value, ok := obj[key]; ok {
				require.NoError(t, json.Unmarshal(value, want), key)
			}
		}
		var provider, architecture map[string]json.RawMessage
		check(got, "context_length", new(int))
		check(got, "max_input_tokens", new(int))
		check(got, "max_output_tokens", new(int))
		check(got, "supported_parameters", new([]string))
		check(got, "top_provider", &provider)
		check(provider, "max_completion_tokens", new(int))
		check(got, "architecture", &architecture)
		check(architecture, "input_modalities", new([]string))
		require.Equal(t, string(out), string(publicModelItem(out, "m", meta, flag)))
	})
}
