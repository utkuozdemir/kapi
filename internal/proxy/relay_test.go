package proxy_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/utkuozdemir/kapi/internal/activity"
	"github.com/utkuozdemir/kapi/internal/config"
	"github.com/utkuozdemir/kapi/internal/policy"
	"github.com/utkuozdemir/kapi/internal/proxy"
)

func relaySetup(
	t *testing.T,
	up http.HandlerFunc,
	mod func(*config.Config),
) (*httptest.Server, *proxy.Server, *policy.Engine, *activity.Store) {
	t.Helper()
	us := httptest.NewServer(up)
	t.Cleanup(us.Close)
	cfg := config.Default()
	proxy.SetUpstream(&cfg, config.UpstreamConfig{URL: us.URL})
	cfg.Users = map[string]config.UserConfig{
		"alice": {Name: "Alice", Role: config.RoleAdmin}, "bob": {Name: "Bob", Role: config.RoleMember},
	}
	cfg.Clients = map[string]config.ClientConfig{
		"alice_cli": {User: "alice", Key: "sk-alice"},
		"bob_cli":   {User: "bob", Key: "sk-bob"},
	}
	if mod != nil {
		mod(&cfg)
	}
	eng, err := policy.New(cfg, "", time.Now)
	require.NoError(t, err)
	eng.UpdateDiscoveredModels([]string{"mac/m", "mac/m1"})
	st := activity.NewStore(100, time.Now)
	srv, err := proxy.New(cfg, eng, nil, st, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.CloseClientConnections)
	return ts, srv, eng, st
}

func postChat(ctx context.Context, url, key, body string) (*http.Response, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+key)
	return http.DefaultClient.Do(req)
}

func firstEvent(t *testing.T, st *activity.Store) activity.Record {
	t.Helper()
	var ev []activity.Record
	require.Eventually(t, func() bool {
		ev = st.Recent()
		return len(ev) > 0
	}, 3*time.Second, 10*time.Millisecond)
	return ev[0]
}

func TestClientCancelBeforeHeadersReason(t *testing.T) {
	started := make(chan struct{})
	ts, _, _, st := relaySetup(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		close(started)
		<-r.Context().Done()
	}, nil)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-started; cancel() }()
	_, err := postChat(ctx, ts.URL, "sk-alice", `{"model":"m"}`)
	require.Error(t, err)
	ev := firstEvent(t, st)
	require.Equal(t, 499, ev.Status)
	require.Equal(t, "client_canceled", ev.Reason)
}

func TestBodyReadTimeoutWithContentLength(t *testing.T) {
	ts, srv, _, _ := relaySetup(t, func(http.ResponseWriter, *http.Request) {}, nil)
	srv.SetBodyReadTimeout(100 * time.Millisecond)
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	defer c.Close()
	fmt.Fprintf(
		c,
		"POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer sk-alice\r\nContent-Length: 1000\r\n\r\n{\"model\":",
	)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	require.NoError(t, err, "no response 3s after a 100ms body read timeout")
	require.Equal(t, 408, resp.StatusCode)
}

func TestClientCloseAfterDoneIsSuccess(t *testing.T) {
	ts, _, _, st := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(
			w,
			"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5}}\n\ndata: [DONE]\n\n",
		)
		w.(http.Flusher).Flush()
		time.Sleep(20 * time.Millisecond)
	}, nil)
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	body := `{"model":"m","stream":true}`
	fmt.Fprintf(
		c,
		"POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer sk-alice\r\nContent-Length: %d\r\n\r\n%s",
		len(body),
		body,
	)
	sc := bufio.NewScanner(c)
	for sc.Scan() {
		if sc.Text() == "data: [DONE]" {
			break
		}
	}
	_ = c.Close()
	ev := firstEvent(t, st)
	require.Equal(t, 200, ev.Status, ev.Reason)
}

// Ollama resolves "llama3" to "llama3:latest".
func TestDisabledModelAppliesToNameWithoutTag(t *testing.T) {
	ts, srv, eng, _ := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"llama3:latest"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}, func(c *config.Config) {
		up := c.Upstreams["mac"]
		up.Type = "ollama"
		proxy.SetUpstream(c, up)
		c.Policy.DefaultMemberAccess = config.MemberAccessAllow
	})
	require.NoError(t, srv.RefreshModels(t.Context()))
	require.NoError(t, eng.SetModelMemberEnabled("mac/llama3:latest", false))
	for _, m := range []string{"llama3:latest", "llama3"} {
		resp, err := postChat(t.Context(), ts.URL, "sk-bob", `{"model":"`+m+`"}`)
		require.NoError(t, err)
		_ = resp.Body.Close()
		t.Log(m, resp.StatusCode)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: member reached a disabled model, status %d", m, resp.StatusCode)
		}
	}
}

func TestStripModelPrefixKeepsBody(t *testing.T) {
	var got string
	ts, _, _, _ := relaySetup( //nolint:dogsled // only the URL is needed

		t,
		func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			got = string(b)
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{}`)
		},
		func(c *config.Config) { c.StripModelPrefixes = []string{"openai/"} },
	)
	resp, err := postChat(
		t.Context(),
		ts.URL,
		"sk-alice",
		`{"model":"openai/m","messages":[{"role":"user","content":"a<b"}],"max_tokens":5}`,
	)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.JSONEq(t, `{"model":"m","messages":[{"role":"user","content":"a<b"}],"max_tokens":5}`, got)
}

func TestStalledClientReleasesSlot(t *testing.T) {
	for _, ct := range []string{"application/json", "image/png"} {
		t.Run(ct, func(t *testing.T) { testStalledClient(t, ct) })
	}
}

func testStalledClient(t *testing.T, ct string) {
	t.Helper()

	big := `{"data":"` + strings.Repeat("x", 25<<20) + `"}`
	ts, _, eng, _ := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", ct)
		_, _ = io.WriteString(w, big)
	}, func(c *config.Config) {
		up := c.Upstreams["mac"]
		up.StreamWriteTimeout = 200 * time.Millisecond
		proxy.SetUpstream(c, up)
	})
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	defer c.Close()
	body := `{"model":"m"}`
	fmt.Fprintf(
		c,
		"POST /v1/images/generations HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer sk-alice\r\nContent-Length: %d\r\n\r\n%s",
		len(body),
		body,
	)
	require.Eventually(
		t,
		func() bool { return len(eng.Snapshot().ActiveRequests) == 1 },
		2*time.Second,
		time.Millisecond,
	)
	require.Eventually(
		t,
		func() bool { return len(eng.Snapshot().ActiveRequests) == 0 },
		4*time.Second,
		20*time.Millisecond,
		"lease still held 4s after a 200ms stream_write_timeout",
	)
}

func TestSSEHeadersFlushedBeforeFirstBodyByte(t *testing.T) {
	t.Parallel()

	releaseBody := make(chan struct{})
	ts, _, _, _ := relaySetup( //nolint:dogsled // only the URL is needed
		t,
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			select {
			case <-releaseBody:
			case <-r.Context().Done():
				return
			}
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			w.(http.Flusher).Flush()
		},
		nil,
	)

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()

	// Do returns as soon as HTTP response headers arrive, before the upstream writes any body byte.
	resp, err := postChat(ctx, ts.URL, "sk-alice", `{"model":"m","stream":true}`)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Contains(t, resp.Header.Get("Content-Type"), "text/event-stream")

	close(releaseBody)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Contains(t, string(body), "[DONE]")
}

func TestAdminCancelDuringRetryBackoffReturns503Promptly(t *testing.T) {
	t.Parallel()

	firstAttempt := make(chan struct{})
	release507 := make(chan struct{})
	ts, _, eng, st := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		select {
		case <-firstAttempt:
		default:
			close(firstAttempt)
		}
		select {
		case <-release507:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInsufficientStorage)
		_, _ = io.WriteString(w, `{"error":{"message":"insufficient memory"}}`)
		w.(http.Flusher).Flush()
	}, func(c *config.Config) {
		qt := 10 * time.Second
		c.Pools = map[string]config.PoolConfig{"mac": {MaxConcurrentRequests: 1, QueueTimeout: &qt}}
	})

	type result struct {
		resp *http.Response
		err  error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		resp, err := postChat(t.Context(), ts.URL, "sk-alice", `{"model":"m"}`)
		done <- result{resp: resp, err: err}
	}()

	select {
	case <-firstAttempt:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for first upstream attempt")
	}

	var firstStartedAt time.Time
	require.Eventually(t, func() bool {
		reqs := eng.Snapshot().ActiveRequestList
		if len(reqs) != 1 {
			return false
		}
		firstStartedAt = reqs[0].StartedAt

		return true
	}, 2*time.Second, 2*time.Millisecond)
	close(release507)

	// Wait until the request has reacquired its retry lease (a new StartedAt) and entered retryBackoff.
	require.Eventually(t, func() bool {
		reqs := eng.Snapshot().ActiveRequestList
		if len(reqs) != 1 || reqs[0].StartedAt.Equal(firstStartedAt) {
			return false
		}

		return eng.CancelRequest(reqs[0].ID)
	}, 2*time.Second, 5*time.Millisecond)

	var res result
	select {
	case res = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for canceled response")
	}
	require.NoError(t, res.err)
	defer res.resp.Body.Close()
	elapsed := time.Since(start)
	require.Equal(t, http.StatusServiceUnavailable, res.resp.StatusCode)
	require.Less(t, elapsed, 2*time.Second, "cancel during retryBackoff should not wait the full 3s backoff")

	ev := firstEvent(t, st)
	require.Equal(t, http.StatusServiceUnavailable, ev.Status)
	require.Equal(t, "request_canceled", ev.Reason)
}

func TestSlowStreamingRequestBodySucceedsPastIdleTimeout(t *testing.T) {
	t.Parallel()

	ts, srv, _, _ := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
	}, nil)
	srv.SetBodyReadTimeout(120 * time.Millisecond)

	pr, pw := io.Pipe()
	go func() {
		chunks := []string{
			`{"model":"m",`,
			`"messages":[{"role":"user",`,
			`"content":"hello `,
			`world"}]}`,
		}
		for _, ch := range chunks {
			time.Sleep(50 * time.Millisecond)
			_, _ = io.WriteString(pw, ch)
		}
		_ = pw.Close()
	}()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, ts.URL+"/v1/chat/completions", pr)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sk-alice")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestStalledJSONWriteRecordsClientCanceledWithUsage(t *testing.T) {
	big := `{"usage":{"prompt_tokens":42,"completion_tokens":17},"data":"` + strings.Repeat("x", 25<<20) + `"}`
	ts, _, eng, st := relaySetup(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, big)
	}, func(c *config.Config) {
		up := c.Upstreams["mac"]
		up.StreamWriteTimeout = 150 * time.Millisecond
		proxy.SetUpstream(c, up)
	})

	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", ts.Listener.Addr().String())
	require.NoError(t, err)
	defer c.Close()

	body := `{"model":"m"}`
	fmt.Fprintf(
		c,
		"POST /v1/chat/completions HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer sk-alice\r\nContent-Length: %d\r\n\r\n%s",
		len(body),
		body,
	)

	require.Eventually(t, func() bool {
		return len(eng.Snapshot().ActiveRequests) == 0 && len(st.Recent()) > 0
	}, 4*time.Second, 20*time.Millisecond)

	ev := firstEvent(t, st)
	require.Equal(t, 499, ev.Status)
	require.Equal(t, "client_canceled", ev.Reason)
	require.True(t, ev.HasUsage)
	require.Equal(t, int64(42), ev.InputTokens)
	require.Equal(t, int64(17), ev.OutputTokens)
}
