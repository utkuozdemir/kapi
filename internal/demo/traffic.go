package demo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"time"
)

// liveUser represents a user who sends requests while the demo runs.
type liveUser struct {
	habit     habit
	startsIn  time.Duration
	pauseLow  float64 // seconds between two sessions
	pauseHigh float64
}

// Alice and Bob use two models which do not fit into the memory of the Mac Studio together, and Frank and David do the
// same on the DGX Spark, so one of them waits every now and then.
var liveUsers = []liveUser{
	{habit{codingSession, "alice_opencode", nemoChonk, chatCompletions, 1}, 0, 120, 300},
	{habit{chatSession, "bob_open_webui", qwen4, chatCompletions, 1}, 3 * time.Second, 10, 40},
	{habit{codingSession, "david_cline", inkling, chatCompletions, 1}, time.Second, 240, 480},
	{habit{voiceSession, "elena_home_assistant", dory, chatCompletions, 1}, 9 * time.Second, 50, 160},
	{habit{documentSession, "frank_paperless", paddleOCR, chatCompletions, 1}, 16 * time.Second, 90, 240},
	{habit{imageSession, "david_open_webui", flux, "/v1/images/generations", 1}, 40 * time.Second, 240, 600},
	{habit{chatSession, "carol_open_webui", mistralFlash, chatCompletions, 1}, 75 * time.Second, 300, 600},
	{habit{chatSession, "frank_n8n", gptOSS, chatCompletions, 1}, 5 * time.Second, 30, 120},
	{habit{chatSession, "david_open_webui", nemotron, chatCompletions, 1}, 60 * time.Second, 200, 400},
	{habit{chatSession, "alice_open_webui", sonnet, chatCompletions, 1}, 12 * time.Second, 60, 180},
}

// StartTraffic sends the requests of the demo users to the passed proxy until the context is done.
//
// They are real HTTP requests, so a canceled or refused one behaves as it does with real clients.
func StartTraffic(ctx context.Context, proxy http.Handler) {
	server := httptest.NewServer(proxy)
	context.AfterFunc(ctx, server.Close)

	for _, u := range liveUsers {
		go func() {
			rng := rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) //nolint:gosec // simulated behavior
			wait(ctx, u.startsIn)
			for ctx.Err() == nil {
				runSession(ctx, server.URL, newSession(rng, u.habit))
				wait(ctx, secondsBetween(rng, u.pauseLow, u.pauseHigh))
			}
		}()
	}
}

func runSession(ctx context.Context, proxyURL string, s *session) {
	for ctx.Err() == nil {
		req, ok := s.next()
		if !ok {
			return
		}
		if send(ctx, proxyURL, req) != http.StatusOK {
			return
		}
		wait(ctx, req.pause)
	}
}

func wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// send returns the status of the answer, or 0 when there is none. The session continues after an interrupted answer.
func send(ctx context.Context, proxyURL string, req request) int {
	body, contentType := requestBody(req)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, proxyURL+req.endpoint, body)
	if err != nil {
		return 0
	}
	r.Header.Set("Content-Type", contentType)
	r.Header.Set("Authorization", "Bearer "+keyPrefix+req.client)

	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, res.Body)

	return res.StatusCode
}

func requestBody(req request) (body io.Reader, contentType string) {
	var buf bytes.Buffer
	if req.model == whisper {
		form := multipart.NewWriter(&buf)
		_ = form.WriteField("model", req.model)
		_ = form.Close()

		return &buf, form.FormDataContentType()
	}

	m := modelByID(req.model)
	_, _ = fmt.Fprintf(&buf,
		`{"model":%q,"stream":%t,"simulation":{"prompt_tokens":%d,"cached_tokens":%d,"output_tokens":%d}}`,
		m.fullName(), m.outputTPS > 0, req.promptTokens, req.cachedTokens, req.outputTokens)

	return &buf, "application/json"
}
