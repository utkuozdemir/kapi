package usage_test

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/usage"
)

func TestExtractRequestMetaAndSplice(t *testing.T) {
	raw := []byte(`{"messages":[{"role":"user","content":"hi"}],"model":"Qwen4-35B","stream":true}`)
	meta, err := usage.ExtractRequestMeta(raw)
	require.NoError(t, err)
	require.Equal(t, "Qwen4-35B", meta.Model)
	require.True(t, meta.Stream)
	require.False(t, meta.HasStreamOptions)

	spliced := usage.RewriteRequest(raw, &meta, "", true)
	require.True(t, json.Valid(spliced))
	require.Contains(t, string(spliced), `"messages":[{"role":"user","content":"hi"}]`)
	splicedMeta, err := usage.ExtractRequestMeta(spliced)
	require.NoError(t, err)
	require.True(t, splicedMeta.HasStreamOptions)

	_, err = usage.ExtractRequestMeta([]byte(`{invalid`))
	require.Error(t, err)
}

func TestExtractRequestMetaStrictKeys(t *testing.T) {
	t.Run("exact_model_key", func(t *testing.T) {
		meta, err := usage.ExtractRequestMeta(
			[]byte(`{"model":"allowed","stream":true,"stream_options":{"include_usage":true}}`),
		)
		require.NoError(t, err)
		require.Equal(t, "allowed", meta.Model)
		require.True(t, meta.Stream)
		require.True(t, meta.HasStreamOptions)
	})

	t.Run("wrong_case_model_key_is_ignored", func(t *testing.T) {
		meta, err := usage.ExtractRequestMeta([]byte(`{"Model":"allowed","Stream":true,"Stream_Options":{}}`))
		require.NoError(t, err)
		require.Empty(t, meta.Model)
		require.False(t, meta.Stream)
		require.False(t, meta.HasStreamOptions)
	})

	t.Run("duplicate_case_insensitive_model_key", func(t *testing.T) {
		_, err := usage.ExtractRequestMeta([]byte(`{"model":"forbidden","Model":"allowed"}`))
		require.ErrorIs(t, err, usage.ErrDuplicateModelKey)
	})

	t.Run("duplicate_exact_model_key", func(t *testing.T) {
		_, err := usage.ExtractRequestMeta([]byte(`{"model":"forbidden","model":"allowed"}`))
		require.ErrorIs(t, err, usage.ErrDuplicateModelKey)
	})

	t.Run("non_object_json_rejected", func(t *testing.T) {
		for _, body := range []string{`null`, `[]`, `"hi"`, `123`} {
			_, err := usage.ExtractRequestMeta([]byte(body))
			require.Error(t, err, "body=%s", body)
		}
	})

	t.Run("non_string_model_rejected", func(t *testing.T) {
		_, err := usage.ExtractRequestMeta([]byte(`{"model":123}`))
		require.Error(t, err)
	})
}

func TestStreamObserverOpenAI(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	step := 0
	clock := func() time.Time {
		step++
		return now.Add(time.Duration(step) * 500 * time.Millisecond)
	}

	obs := usage.NewStreamObserver(usage.EndpointChatCompletions, clock)
	obs.Feed([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n"))
	obs.Feed([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello\"}}]}\n\n"))
	obs.Feed([]byte("data: {\"choices\":[{\"delta\":{\"content\":\" world\"}}]}\n\n"))
	obs.Feed(
		[]byte(
			"data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1000,\"completion_tokens\":20,\"prompt_tokens_details\":{\"cached_tokens\":900}}}\n\n",
		),
	)
	obs.Feed([]byte("data: [DONE]\n\n"))

	sum := obs.Finish()
	require.True(t, sum.HasUsage)
	require.Equal(t, int64(1000), sum.InputTokens)
	require.Equal(t, int64(900), sum.CacheReadTokens)
	require.Equal(t, int64(20), sum.OutputTokens)
	require.InDelta(t, 0.5, sum.DecodeSeconds(), 0.001)
}

func TestStreamObserverResponsesIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	obs := usage.NewStreamObserver(usage.EndpointResponses, func() time.Time { return now })
	obs.Feed([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\n"))
	obs.Feed(
		[]byte(
			"data: {\"type\":\"response.incomplete\",\"response\":{\"usage\":{\"input_tokens\":500,\"output_tokens\":50,\"input_tokens_details\":{\"cached_tokens\":400}}}}\n\n",
		),
	)

	sum := obs.Finish()
	require.True(t, sum.HasUsage)
	require.Equal(t, int64(500), sum.InputTokens)
	require.Equal(t, int64(400), sum.CacheReadTokens)
	require.Equal(t, int64(50), sum.OutputTokens)
}

func TestStreamObserverAnthropicCacheControlNormalization(t *testing.T) {
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
	obs := usage.NewStreamObserver(usage.EndpointMessages, func() time.Time { return now })

	// oMLX v0.8.5 emits input_tokens=0 in message_start when cache_control is active,
	// then supplies cache_creation_input_tokens, cache_read_input_tokens, and output_tokens in message_delta.
	obs.Feed(
		[]byte(
			"data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":0,\"output_tokens\":0}}}\n\n",
		),
	)
	obs.Feed([]byte("data: {\"type\":\"content_block_delta\",\"delta\":{\"text\":\"ok\"}}\n\n"))
	obs.Feed(
		[]byte(
			"data: {\"type\":\"message_delta\",\"usage\":{\"input_tokens\":0,\"cache_creation_input_tokens\":10000,\"cache_read_input_tokens\":90000,\"output_tokens\":120}}\n\n",
		),
	)

	sum := obs.Finish()
	require.True(t, sum.HasUsage)
	require.Equal(t, int64(100000), sum.InputTokens)
	require.Equal(t, int64(90000), sum.CacheReadTokens)
	require.Equal(t, int64(120), sum.OutputTokens)
}

func TestParseJSONUsage(t *testing.T) {
	msgBody := []byte(
		`{"usage":{"input_tokens":50,"cache_creation_input_tokens":100,"cache_read_input_tokens":850,"output_tokens":40}}`,
	)
	sum := usage.ParseJSONUsage(usage.EndpointMessages, msgBody)
	require.True(t, sum.HasUsage)
	require.Equal(t, int64(1000), sum.InputTokens)
	require.Equal(t, int64(850), sum.CacheReadTokens)
	require.Equal(t, int64(40), sum.OutputTokens)
}

func TestCompactionIsCounted(t *testing.T) {
	t.Parallel()

	const u = `"usage":{"input_tokens":5,"output_tokens":7,"iterations":[
		{"type":"compaction","input_tokens":86,"output_tokens":92},
		{"type":"message","input_tokens":5,"cache_read_input_tokens":10,"output_tokens":7}]}`

	stream := strings.ReplaceAll("data: {\"type\":\"message_delta\","+u+"}", "\n", "") + "\n\n"
	obs := usage.NewStreamObserver(usage.EndpointMessages, nil)
	obs.Feed([]byte("data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n" + stream))
	for _, sum := range []usage.Summary{
		usage.ParseJSONUsage(usage.EndpointMessages, []byte("{"+u+"}")), obs.Finish(),
	} {
		require.Equal(t, int64(101), sum.InputTokens)
		require.Equal(t, int64(10), sum.CacheReadTokens)
		require.Equal(t, int64(99), sum.OutputTokens)
	}
}

func TestToolWithoutInputIsTheFirstToken(t *testing.T) {
	t.Parallel()

	obs := usage.NewStreamObserver(usage.EndpointMessages, nil)
	obs.Feed([]byte(`data: {"type":"content_block_start","content_block":{"type":"text","text":""}}` + "\n\n"))
	first, _ := obs.Progress()
	require.True(t, first.IsZero())
	obs.Feed([]byte(`data: {"type":"content_block_start","content_block":{"type":"tool_use","name":"ping"}}` + "\n\n"))
	first, _ = obs.Progress()
	require.False(t, first.IsZero())
}

func TestUsageOfImagesAndTranscriptions(t *testing.T) {
	t.Parallel()

	const u = `"usage":{"input_tokens":10,"output_tokens":2}}`
	sums := make([]usage.Summary, 0, 3)
	sums = append(sums, usage.ParseJSONUsage(usage.EndpointImagesGenerations, []byte(`{"data":[],`+u)))
	for endpoint, event := range map[usage.Endpoint]string{
		usage.EndpointAudioTranscriptions: "transcript.text.done",
		usage.EndpointImagesEdits:         "image_edit.completed",
	} {
		obs := usage.NewStreamObserver(endpoint, nil)
		obs.Feed([]byte(`data: {"type":"` + event + `",` + u + "\n\n"))
		sums = append(sums, obs.Finish())
	}
	for _, sum := range sums {
		require.Equal(t, int64(10), sum.InputTokens)
		require.Equal(t, int64(2), sum.OutputTokens)
	}

	require.False(t, usage.ParseJSONUsage(usage.EndpointAudioTranscriptions,
		[]byte(`{"text":"hi","usage":{"type":"duration","seconds":3}}`)).HasUsage)
}

func FuzzOtherModels(f *testing.F) {
	f.Add([]byte(`{"models":["a"],"fallbacks":[{"model":"b"}],"tools":[{"parameters":{"model":"c"}}],"plugins":1}`))
	f.Add([]byte(`{"tools":[{"type":"openrouter:subagent","parameters":{"tools":[{"type":"openrouter:fusion"}]}}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		names, _ := usage.OtherModels(data)
		require.NotContains(t, names, "")
		_ = usage.HasError(data)
	})
}

func TestThinkingTokensOnlyInTheTotal(t *testing.T) {
	t.Parallel()

	const google = `{"usage":{"completion_tokens":2,"prompt_tokens":21,"total_tokens":996}}`

	require.Equal(t, int64(975), usage.ParseJSONUsage(usage.EndpointChatCompletions, []byte(google)).OutputTokens)

	obs := usage.NewStreamObserver(usage.EndpointChatCompletions, nil)
	obs.Feed([]byte("data: " + google + "\n\n"))
	require.Equal(t, int64(975), obs.Finish().OutputTokens)

	// An upstream which reports no total, or no output for embeddings.
	require.Equal(t, int64(2), usage.ParseJSONUsage(usage.EndpointChatCompletions,
		[]byte(`{"usage":{"completion_tokens":2,"prompt_tokens":21}}`)).OutputTokens)
	require.Zero(t, usage.ParseJSONUsage(usage.EndpointEmbeddings,
		[]byte(`{"usage":{"prompt_tokens":21,"total_tokens":21}}`)).OutputTokens)
	require.Equal(t, usage.Summary{HasUsage: true, InputTokens: 42},
		usage.ParseJSONUsage(usage.EndpointEmbeddings, []byte(`{"usage":{"total_tokens":42}}`)))
}

func TestStreamObserverDetectsStreamErrors(t *testing.T) {
	t.Run("openai_omlx_queue_full", func(t *testing.T) {
		obs := usage.NewStreamObserver(usage.EndpointChatCompletions, time.Now)
		obs.Feed(
			[]byte(
				"data: {\"error\":{\"message\":\"Scheduler waiting queue full: 32 >= 32\",\"type\":\"server_error\"}}\n\ndata: [DONE]\n\n",
			),
		)
		require.True(t, obs.Finish().StreamError)
	})

	t.Run("openai_string_error", func(t *testing.T) {
		obs := usage.NewStreamObserver(usage.EndpointChatCompletions, time.Now)
		obs.Feed([]byte("data: {\"error\":\"queue full\"}\n\n"))
		require.True(t, obs.Finish().StreamError)
	})

	t.Run("error in a choice or in the event of an image", func(t *testing.T) {
		for endpoint, event := range map[usage.Endpoint]string{
			usage.EndpointChatCompletions: `{"choices":[{"delta":{"content":""},"error":{"code":502}}]}`,
			usage.EndpointImagesEdits:     `{"type":"error","error":{"message":"failed"}}`,
		} {
			obs := usage.NewStreamObserver(endpoint, time.Now)
			obs.Feed([]byte("data: " + event + "\n\n"))
			require.True(t, obs.Finish().StreamError)
		}
	})

	t.Run("responses_failed", func(t *testing.T) {
		obs := usage.NewStreamObserver(usage.EndpointResponses, time.Now)
		obs.Feed(
			[]byte(
				"event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"message\":\"upstream overloaded\"}}}\n\n",
			),
		)
		require.True(t, obs.Finish().StreamError)
	})

	t.Run("responses_top_level_error", func(t *testing.T) {
		obs := usage.NewStreamObserver(usage.EndpointResponses, time.Now)
		obs.Feed(
			[]byte(
				"event: error\ndata: {\"type\":\"error\",\"code\":\"server_error\",\"message\":\"Overloaded\",\"sequence_number\":3}\n\n",
			),
		)
		require.True(t, obs.Finish().StreamError)
	})

	t.Run("anthropic_error", func(t *testing.T) {
		obs := usage.NewStreamObserver(usage.EndpointMessages, time.Now)
		obs.Feed(
			[]byte(
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"Overloaded\"}}\n\n",
			),
		)
		require.True(t, obs.Finish().StreamError)
	})

	t.Run("false_positive_guards", func(t *testing.T) {
		cases := []struct {
			ep   usage.Endpoint
			data string
		}{
			{usage.EndpointChatCompletions, "data: {\"error\":null,\"choices\":[]}\n\n"},
			{usage.EndpointChatCompletions, "data: {\"error\":\"\",\"choices\":[]}\n\n"},
			{usage.EndpointChatCompletions, "data: {\"error\":{},\"choices\":[]}\n\n"},
			{usage.EndpointResponses, "data: {\"type\":\"response.created\",\"response\":{\"error\":null}}\n\n"},
			{usage.EndpointMessages, "data: {\"type\":\"message_delta\",\"error\":null}\n\n"},
		}
		for _, tc := range cases {
			obs := usage.NewStreamObserver(tc.ep, time.Now)
			obs.Feed([]byte(tc.data))
			require.False(t, obs.Finish().StreamError)
		}
	})
}

func FuzzExtractRequestMeta(f *testing.F) {
	f.Add([]byte(`{"model":"a","stream":true}`))
	f.Add([]byte(`{"model":"forbidden","Model":"allowed"}`))
	f.Add([]byte(`{"model":"a","model":"b"}`))
	f.Add([]byte(`null`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`{`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		_, _ = usage.ExtractRequestMeta(data)
	})
}

func FuzzStreamObserver(f *testing.F) {
	f.Add([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"))
	f.Add([]byte("data: {\"error\":{\"message\":\"queue full\",\"type\":\"server_error\"}}\n\n"))
	f.Add([]byte("data: [DONE]\n"))
	f.Fuzz(func(_ *testing.T, data []byte) {
		for _, ep := range []usage.Endpoint{
			usage.EndpointChatCompletions,
			usage.EndpointResponses,
			usage.EndpointMessages,
			usage.EndpointAudioTranscriptions,
			usage.EndpointImagesEdits,
		} {
			obs := usage.NewStreamObserver(ep, time.Now)
			obs.Feed(data)
			_ = obs.Finish()
		}
	})
}

func FuzzParseJSONUsage(f *testing.F) {
	f.Add([]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5}}`))
	f.Fuzz(func(_ *testing.T, data []byte) {
		for _, ep := range []usage.Endpoint{
			usage.EndpointChatCompletions,
			usage.EndpointResponses,
			usage.EndpointMessages,
			usage.EndpointEmbeddings,
			usage.EndpointSystemOne,
			usage.EndpointRerank,
			usage.EndpointAudioTranscriptions,
			usage.EndpointAudioSpeech,
			usage.EndpointImagesGenerations,
			usage.EndpointImagesEdits,
		} {
			_ = usage.ParseJSONUsage(ep, data)
		}
	})
}

func TestExtractAndReplaceMultipartModel(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "prefix/whisper-v3"))
	fw, err := w.CreateFormFile("file", "clip.wav")
	require.NoError(t, err)
	_, err = fw.Write([]byte("RIFFfakeaudio"))
	require.NoError(t, err)
	require.NoError(t, w.Close())

	ct := w.FormDataContentType()
	model, err := usage.ExtractMultipartModel(ct, buf.Bytes())
	require.NoError(t, err)
	require.Equal(t, "prefix/whisper-v3", model)

	newCT, replaced, err := usage.ReplaceMultipartModel(ct, buf.Bytes(), "whisper-v3")
	require.NoError(t, err)
	modelAfter, err := usage.ExtractMultipartModel(newCT, replaced)
	require.NoError(t, err)
	require.Equal(t, "whisper-v3", modelAfter)
	require.Contains(t, string(replaced), "RIFFfakeaudio")

	// Duplicate model key (case-insensitive) is rejected.
	var dup bytes.Buffer
	dw := multipart.NewWriter(&dup)
	require.NoError(t, dw.WriteField("model", "allowed"))
	require.NoError(t, dw.WriteField("Model", "blocked"))
	require.NoError(t, dw.Close())
	_, err = usage.ExtractMultipartModel(dw.FormDataContentType(), dup.Bytes())
	require.ErrorIs(t, err, usage.ErrDuplicateModelKey)
}

func TestParseJSONUsageNonLLM(t *testing.T) {
	sysSum := usage.ParseJSONUsage(
		usage.EndpointSystemOne,
		[]byte(`{"usage":{"input_tokens":120,"output_tokens":0}}`),
	)
	require.True(t, sysSum.HasUsage)
	require.Equal(t, int64(120), sysSum.InputTokens)
	require.Equal(t, int64(0), sysSum.OutputTokens)

	rrSum := usage.ParseJSONUsage(
		usage.EndpointRerank,
		[]byte(`{"usage":{"total_tokens":88}}`),
	)
	require.True(t, rrSum.HasUsage)
	require.Equal(t, int64(88), rrSum.InputTokens)

	imgSum := usage.ParseJSONUsage(usage.EndpointImagesGenerations, []byte(`{"data":[{"b64_json":"abc"}]}`))
	require.False(t, imgSum.HasUsage)
}

func FuzzExtractMultipartModel(f *testing.F) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("model", "m1")
	_ = w.Close()
	f.Add(w.FormDataContentType(), buf.Bytes())
	f.Add(
		"multipart/form-data; boundary=abc",
		[]byte("--abc\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nm1\r\n--abc--"),
	)
	f.Add("application/json", []byte(`{"model":"m1"}`))

	f.Fuzz(func(_ *testing.T, ct string, data []byte) {
		_, _ = usage.ExtractMultipartModel(ct, data)
	})
}

func FuzzReplaceMultipartModel(f *testing.F) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	_ = w.WriteField("model", "prefix/m1")
	fw, _ := w.CreateFormFile("file", "audio.wav")
	_, _ = fw.Write([]byte("RIFF"))
	_ = w.Close()

	f.Add(w.FormDataContentType(), buf.Bytes(), "m1")
	f.Add(
		"multipart/form-data; boundary=x",
		[]byte("--x\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\na\r\n--x--"),
		"b",
	)
	f.Add("text/plain", []byte("not multipart"), "m1")

	f.Fuzz(func(t *testing.T, ct string, data []byte, newModel string) {
		orig, origErr := usage.ExtractMultipartModel(ct, data)
		newCT, replaced, err := usage.ReplaceMultipartModel(ct, data, newModel)
		if err != nil {
			return
		}

		if origErr == nil && orig != "" && len(newModel) <= usage.MaxModelBytes {
			got, gotErr := usage.ExtractMultipartModel(newCT, replaced)
			if gotErr == nil {
				trimmed := bytes.TrimSpace([]byte(newModel))
				require.Equal(t, string(trimmed), got)
			}
		}
	})
}

func TestExtractMultipartModelRejectsOversizedBeforeTrim(t *testing.T) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	require.NoError(t, w.WriteField("model", "m"+string(bytes.Repeat([]byte(" "), 257))+"other"))
	require.NoError(t, w.Close())

	_, err := usage.ExtractMultipartModel(w.FormDataContentType(), buf.Bytes())
	require.ErrorIs(t, err, usage.ErrModelTooLong)
}

func TestOtherModelsHardening(t *testing.T) {
	t.Parallel()

	t.Run("duplicate routing keys are all checked", func(t *testing.T) {
		t.Parallel()
		body := []byte(`{"model":"a","models":["allowed"],"models":["secret"]}`)
		got, err := usage.OtherModels(body)
		require.NoError(t, err)
		require.Equal(t, []string{"allowed", "secret"}, got)
	})

	t.Run("mismatched types for tool model fields are rejected", func(t *testing.T) {
		t.Parallel()
		cases := []string{
			`{"model":"a","tools":[{"type":"openrouter:advisor","parameters":{"model":["b"]}}]}`,
			`{"model":"a","tools":[{"type":"openrouter:fusion","parameters":{"analysis_models":"b"}}]}`,
			`{"model":"a","tools":[{"type":"openrouter:image_generation","parameters":{"model":123}}]}`,
		}
		for _, tc := range cases {
			_, err := usage.OtherModels([]byte(tc))
			require.Error(t, err, tc)
		}
	})

	t.Run("multi-level subagent nesting is checked", func(t *testing.T) {
		t.Parallel()
		body := []byte(
			`{"model":"a","tools":[{"type":"openrouter:subagent","parameters":{"tools":[` +
				`{"type":"openrouter:subagent","parameters":{"tools":[` +
				`{"type":"openrouter:advisor","parameters":{"model":"deep-secret"}}]}}` +
				`]}}]}`,
		)
		got, err := usage.OtherModels(body)
		require.NoError(t, err)
		require.Equal(t, []string{"deep-secret"}, got)
	})

	t.Run("excessive subagent nesting depth is rejected", func(t *testing.T) {
		t.Parallel()
		inner := `{"type":"openrouter:advisor","parameters":{"model":"m"}}`
		for range 20 {
			inner = `{"type":"openrouter:subagent","parameters":{"tools":[` + inner + `]}}`
		}
		_, err := usage.OtherModels([]byte(`{"model":"a","tools":[` + inner + `]}`))
		require.Error(t, err)
	})

	t.Run("duplicate parameters objects on required-model tools are rejected", func(t *testing.T) {
		t.Parallel()
		cases := []string{
			`{"model":"a","tools":[{"type":"openrouter:advisor","parameters":{},"parameters":{"model":"b"}}]}`,
			`{"model":"a","tools":[{"type":"openrouter:advisor","parameters":{"model":"b"},"parameters":{}}]}`,
			`{"model":"a","tools":[{"type":"openrouter:advisor","parameters":{"model":"b"},"parameters":null}]}`,
		}
		for _, tc := range cases {
			_, err := usage.OtherModels([]byte(tc))
			require.Error(t, err, tc)
		}
	})

	t.Run("responses function tool schema with model property stays allowed", func(t *testing.T) {
		t.Parallel()
		body := []byte(
			`{"model":"a","tools":[{"type":"function","name":"lookup","parameters":` +
				`{"type":"object","properties":{"model":{"type":"string"}}}}]}`,
		)
		got, err := usage.OtherModels(body)
		require.NoError(t, err)
		require.Empty(t, got)
	})
}

func TestExtractRequestMetaAndRewrite(t *testing.T) {
	t.Parallel()

	t.Run("messages before model with invalid utf8 and combined rewrite", func(t *testing.T) {
		t.Parallel()
		body := append([]byte(`{"messages":[{"role":"user","content":"bad `), 0xff)
		body = append(body, []byte(`"}],"stream":true,"model":"mac/qwen"}`)...)
		meta, err := usage.ExtractRequestMeta(body)
		require.NoError(t, err)
		require.Equal(t, "mac/qwen", meta.Model)
		require.True(t, meta.Stream)

		rewritten := usage.RewriteRequest(body, &meta, "qwen", true)
		require.Contains(t, string(rewritten), `"model":"qwen"`)
		require.Contains(t, string(rewritten), `"stream_options":{"include_usage":true}`)
	})

	t.Run("trailing tokens after root object are rejected", func(t *testing.T) {
		t.Parallel()
		_, err := usage.ExtractRequestMeta([]byte(`{"model":"m"} trailing`))
		require.Error(t, err)
	})

	t.Run("truncated JSON response does not record usage", func(t *testing.T) {
		t.Parallel()
		sum := usage.ParseJSONUsage(
			usage.EndpointChatCompletions,
			[]byte(`{"usage":{"prompt_tokens":10,"completion_tokens":5}`),
		)
		require.False(t, sum.HasUsage)
	})
}

func TestStreamObserverOversizedLineDiscard(t *testing.T) {
	t.Parallel()

	obs := usage.NewStreamObserver(usage.EndpointChatCompletions, time.Now)
	big := append([]byte("data: "), bytes.Repeat([]byte("x"), 5<<20)...)
	// Feed oversized line across multiple chunks without a newline until the end.
	obs.Feed(big[:2<<20])
	obs.Feed(big[2<<20:])
	obs.Feed(
		[]byte(
			"\n\ndata: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":12,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n",
		),
	)

	sum := obs.Finish()
	require.True(t, sum.HasUsage)
	require.Equal(t, int64(12), sum.InputTokens)
	require.Equal(t, int64(4), sum.OutputTokens)
	require.True(t, sum.Completed)
}

func FuzzExtractRequestMetaAndRewrite(f *testing.F) {
	f.Add([]byte(`{"model":"mac/qwen","stream":true,"messages":[{"role":"user","content":"hi"}]}`), "qwen", true)
	f.Add(
		[]byte(`{"model":"a","models":["b","c"],"tools":[{"type":"openrouter:advisor","parameters":{"model":"d"}}]}`),
		"x",
		false,
	)
	f.Add([]byte(`{}`), `quote"and\slash`, true)
	f.Add([]byte(`{"model":"a"} trailing`), "b", false)

	f.Fuzz(func(t *testing.T, body []byte, newModel string, addStreamOpts bool) {
		meta, err := usage.ExtractRequestMeta(body)
		if err != nil {
			return
		}
		_, _ = usage.OtherModelsFromMeta(&meta)
		rewritten := usage.RewriteRequest(body, &meta, newModel, addStreamOpts)
		if json.Valid(body) {
			require.True(t, json.Valid(rewritten))
		}
	})
}
