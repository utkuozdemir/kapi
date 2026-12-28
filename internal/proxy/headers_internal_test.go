package proxy

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/config"
)

func answersMemoryFull(t *testing.T, status int, body string) bool {
	t.Helper()

	target := &upstreamTarget{cfg: config.UpstreamConfig{RetryOnStatus: []int{http.StatusInsufficientStorage}}}
	resp := &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
	full := isMemoryFull(target, resp)

	after, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.True(t, bytes.Equal([]byte(body), after), "the client gets the whole body")

	return full
}

func TestIsMemoryFull(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"status from the config", 507, `{"error":{"message":"m","code":null}}`, true},
		{"prompt", 400, `{"error":{"message":"m","param":null,"code":"prefill_memory_exceeded"}}`, true},
		{"prompt, Anthropic format", 400, `{"type":"error","error":{"code":"prefill_memory_exceeded"}}`, true},
		{"stopped", 400, `{"error":{"code":"prefill_memory_aborted"}}`, true},
		{"while writing the answer", 503, `{"error":{"code":"decode_memory_exceeded"}}`, true},
		{"too long for the model", 400, `{"error":{"code":"context_length_exceeded"}}`, false},
		{"only in the text", 400, `{"error":{"message":"prefill_memory_exceeded","code":null}}`, false},
		{"code is a number, as in llama.cpp", 400, `{"error":{"code":400}}`, false},
		{"error is a text", 500, `{"error":"prefill_memory_exceeded"}`, false},
		{"no error", 200, `{"error":{"code":"prefill_memory_exceeded"}}`, false},
		{"long body", 400, strings.Repeat("x", maxProblemBytes+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, answersMemoryFull(t, tc.status, tc.body))
		})
	}
}

func FuzzIsMemoryFull(f *testing.F) {
	f.Add(400, `{"error":{"code":"prefill_memory_exceeded"}}`)
	f.Add(503, `{"error":null}`)
	f.Add(400, `{invalid`)

	f.Fuzz(func(t *testing.T, status int, body string) {
		if answersMemoryFull(t, status, body) && status != http.StatusInsufficientStorage {
			require.GreaterOrEqual(t, status, http.StatusBadRequest)
		}
	})
}
