package usage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"slices"
	"strings"
	"time"
)

// Endpoint identifies a supported inference route.
type Endpoint string

const (
	EndpointChatCompletions     Endpoint = "/v1/chat/completions"
	EndpointResponses           Endpoint = "/v1/responses"
	EndpointCompletions         Endpoint = "/v1/completions"
	EndpointEmbeddings          Endpoint = "/v1/embeddings"
	EndpointMessages            Endpoint = "/v1/messages"
	EndpointCountTokens         Endpoint = "/v1/messages/count_tokens" //nolint:gosec // a path
	EndpointAudioTranscriptions Endpoint = "/v1/audio/transcriptions"
	EndpointAudioSpeech         Endpoint = "/v1/audio/speech"
	EndpointRerank              Endpoint = "/v1/rerank"
	EndpointSystemOne           Endpoint = "/v1/systemone"
	EndpointImagesGenerations   Endpoint = "/v1/images/generations"
	EndpointImagesEdits         Endpoint = "/v1/images/edits"
)

// RequestMeta holds the minimal fields extracted from an inference POST body.
type RequestMeta struct {
	Model            string
	Stream           bool
	HasStreamOptions bool
}

// MaxModelBytes is the maximum allowed length of a request model name.
const MaxModelBytes = 256

// ErrDuplicateModelKey is returned when a request body contains more than one
// top-level key matching "model" case-insensitively.
var ErrDuplicateModelKey = errors.New("duplicate model key")

// ErrModelTooLong is returned when a multipart model field exceeds MaxModelBytes before trimming.
var ErrModelTooLong = errors.New("model name exceeds maximum length")

// ExtractRequestMeta decodes only the exact top-level model, stream, and stream_options fields.
func ExtractRequestMeta(body []byte) (RequestMeta, error) {
	if !json.Valid(body) {
		return RequestMeta{}, errors.New("invalid JSON request body")
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	tok, err := dec.Token()
	if err != nil {
		return RequestMeta{}, err
	}

	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return RequestMeta{}, errors.New("request body must be a JSON object")
	}

	var (
		model         string
		stream        bool
		hasOpts       bool
		modelKeyCount int
	)

	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return RequestMeta{}, err
		}

		key, ok := keyTok.(string)
		if !ok {
			return RequestMeta{}, fmt.Errorf("expected object key string, got %T", keyTok)
		}

		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return RequestMeta{}, err
		}

		switch {
		case strings.EqualFold(key, "model"):
			modelKeyCount++
			if modelKeyCount > 1 {
				return RequestMeta{}, ErrDuplicateModelKey
			}

			if key == "model" {
				if err := json.Unmarshal(raw, &model); err != nil {
					return RequestMeta{}, err
				}
			}
		case key == "stream":
			if err := json.Unmarshal(raw, &stream); err != nil {
				return RequestMeta{}, err
			}
		case key == "stream_options":
			trimmed := bytes.TrimSpace(raw)
			hasOpts = len(trimmed) > 0 && string(trimmed) != "null"
		}
	}

	if _, err := dec.Token(); err != nil {
		return RequestMeta{}, err
	}

	return RequestMeta{
		Model:            strings.TrimSpace(model),
		Stream:           stream,
		HasStreamOptions: hasOpts,
	}, nil
}

// toolModelFields are the tools of OpenRouter which can run any model when this parameter is missing. For an advisor,
// the main model picks one, so the prompt can ask for any.
var toolModelFields = map[string]string{
	"openrouter:advisor":          "model",
	"openrouter:fusion":           "analysis_models",
	"openrouter:image_generation": "model",
}

// OtherModels returns the models which a provider can run for a request besides the one in "model": the ones for the
// case that the first one fails, and the ones of the tools and plugins which run at the provider. It returns an error
// when a tool does not name its model.
func OtherModels(body []byte) ([]string, error) {
	var (
		names []string
		err   error
	)
	add := func(raws ...json.RawMessage) {
		for _, raw := range raws {
			var name string
			if json.Unmarshal(raw, &name) == nil && name != "" {
				names = append(names, name)
			}
		}
	}

	// Maps compare the keys exactly, as the providers do.
	req := decodeAs[map[string]json.RawMessage](body)
	add(decodeAs[[]json.RawMessage](req["models"])...)

	// addItems returns the tools which the items can use themselves.
	addItems := func(items []json.RawMessage) []json.RawMessage {
		inner := make([]json.RawMessage, 0, len(items))
		for _, raw := range items {
			item := decodeAs[map[string]json.RawMessage](raw)
			params := decodeAs[map[string]json.RawMessage](item["parameters"])
			for _, fields := range []map[string]json.RawMessage{item, params} {
				add(fields["model"])
				add(decodeAs[[]json.RawMessage](fields["analysis_models"])...)
			}

			tool := decodeAs[string](item["type"])
			if field := toolModelFields[tool]; field != "" && !namesModel(params[field]) {
				err = fmt.Errorf("the tool %s needs %q in its parameters", tool, field)
			}
			inner = append(inner, decodeAs[[]json.RawMessage](params["tools"])...)
		}

		return inner
	}
	for _, key := range []string{"fallbacks", "tools", "plugins"} {
		addItems(addItems(decodeAs[[]json.RawMessage](req[key])))
	}

	return names, err
}

func namesModel(raw json.RawMessage) bool {
	return decodeAs[string](raw) != "" || strings.Join(decodeAs[[]string](raw), "") != ""
}

// decodeAs returns the zero value when the JSON has another type.
func decodeAs[T any](raw json.RawMessage) T {
	var out, zero T
	if json.Unmarshal(raw, &out) != nil {
		return zero
	}

	return out
}

// ExtractMultipartModel extracts the exact "model" form field from a multipart/form-data body.
// Duplicate keys matching "model" case-insensitively are rejected with ErrDuplicateModelKey.
func ExtractMultipartModel(contentType string, body []byte) (string, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		return "", errors.New("request content-type must be multipart/form-data")
	}

	boundary := params["boundary"]
	if boundary == "" {
		return "", errors.New("multipart/form-data boundary is missing")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)

	var (
		model         string
		modelKeyCount int
	)

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return "", fmt.Errorf("read multipart part: %w", err)
		}

		name := part.FormName()
		if !strings.EqualFold(name, "model") {
			_ = part.Close()

			continue
		}

		modelKeyCount++
		if modelKeyCount > 1 {
			_ = part.Close()

			return "", ErrDuplicateModelKey
		}

		raw, readErr := io.ReadAll(io.LimitReader(part, MaxModelBytes+1))
		_ = part.Close()
		if readErr != nil {
			return "", fmt.Errorf("read multipart model field: %w", readErr)
		}

		if name == "model" {
			if len(raw) > MaxModelBytes {
				return "", ErrModelTooLong
			}

			model = strings.TrimSpace(string(raw))
		}
	}

	return model, nil
}

// ReplaceMultipartModel rewrites the exact "model" form field in a multipart/form-data body,
// copying every other part and header verbatim, and returns the new Content-Type and body.
func ReplaceMultipartModel(contentType string, body []byte, newModel string) (string, []byte, error) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "multipart/form-data" {
		return "", nil, errors.New("request content-type must be multipart/form-data")
	}

	boundary := params["boundary"]
	if boundary == "" {
		return "", nil, errors.New("multipart/form-data boundary is missing")
	}

	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var out bytes.Buffer
	writer := multipart.NewWriter(&out)

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return "", nil, fmt.Errorf("read multipart part: %w", err)
		}

		pw, createErr := writer.CreatePart(part.Header)
		if createErr != nil {
			_ = part.Close()

			return "", nil, fmt.Errorf("create multipart part: %w", createErr)
		}

		if part.FormName() == "model" {
			_, copyErr := io.WriteString(pw, newModel)
			_ = part.Close()
			if copyErr != nil {
				return "", nil, fmt.Errorf("write multipart model field: %w", copyErr)
			}

			continue
		}

		_, copyErr := io.Copy(pw, part)
		_ = part.Close()
		if copyErr != nil {
			return "", nil, fmt.Errorf("copy multipart part: %w", copyErr)
		}
	}

	if err := writer.Close(); err != nil {
		return "", nil, fmt.Errorf("close multipart writer: %w", err)
	}

	return writer.FormDataContentType(), out.Bytes(), nil
}

// ReplaceModel rewrites the top-level "model" field of a JSON request body and keeps all other bytes.
// If body is not a JSON object with that field, body is returned unchanged.
func ReplaceModel(body []byte, newModel string) []byte {
	encoded, err := json.Marshal(newModel)
	if err != nil || !json.Valid(body) {
		return body
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	if tok, tokErr := dec.Token(); tokErr != nil || tok != json.Delim('{') {
		return body
	}

	for dec.More() {
		key, keyErr := dec.Token()
		if keyErr != nil {
			return body
		}

		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return body
		}

		if key == "model" {
			end := int(dec.InputOffset())

			return slices.Concat(body[:end-len(value)], encoded, body[end:])
		}
	}

	return body
}

// SpliceStreamOptions inserts "stream_options":{"include_usage":true} before the
// top-level closing brace without re-marshaling JSON keys (preserving KV prompt cache order).
func SpliceStreamOptions(body []byte) []byte {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) < 2 || trimmed[0] != '{' || trimmed[len(trimmed)-1] != '}' {
		return body
	}

	if !json.Valid(trimmed) {
		return body
	}

	inner := bytes.TrimSpace(trimmed[1 : len(trimmed)-1])

	const snippet = `"stream_options":{"include_usage":true}`

	var out bytes.Buffer
	out.Grow(len(trimmed) + len(snippet) + 2)
	out.Write(trimmed[:len(trimmed)-1])

	if len(inner) > 0 {
		out.WriteByte(',')
	}

	out.WriteString(snippet)
	out.WriteByte('}')

	return out.Bytes()
}

// Summary is the normalized token and timing record for one inference request.
// InputTokens is always total prompt tokens (cached plus uncached) across all protocols.
type Summary struct {
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	HasUsage        bool
	FirstTokenAt    time.Time
	LastTokenAt     time.Time
	StreamError     bool
	Completed       bool // the stream reached its final event
}

// DecodeSeconds returns the elapsed decode interval between first and last content deltas.
func (s Summary) DecodeSeconds() float64 {
	if s.FirstTokenAt.IsZero() || s.LastTokenAt.IsZero() || !s.LastTokenAt.After(s.FirstTokenAt) {
		return 0
	}

	return s.LastTokenAt.Sub(s.FirstTokenAt).Seconds()
}

// StreamObserver incrementally parses SSE chunks for one streaming response.
type StreamObserver struct {
	endpoint    Endpoint
	now         func() time.Time
	buf         []byte
	summary     Summary
	tokenChunks int64

	// Anthropic Messages splits usage across message_start and message_delta.
	anthropicInput         int64
	anthropicCacheCreation int64
	anthropicCacheRead     int64
	anthropicOutput        int64
}

// NewStreamObserver creates a streaming SSE parser for the given endpoint.
func NewStreamObserver(endpoint Endpoint, now func() time.Time) *StreamObserver {
	if now == nil {
		now = time.Now
	}

	return &StreamObserver{
		endpoint: endpoint,
		now:      now,
	}
}

const maxSSELineBytes = 4 << 20 // 4 MiB

// Feed ingests raw bytes written to the downstream client and processes complete SSE lines.
func (o *StreamObserver) Feed(chunk []byte) {
	if len(chunk) == 0 {
		return
	}

	o.buf = append(o.buf, chunk...)

	start := 0
	for {
		idx := bytes.IndexByte(o.buf[start:], '\n')
		if idx < 0 {
			break
		}

		line := bytes.TrimRight(o.buf[start:start+idx], "\r")
		start += idx + 1
		if len(line) <= maxSSELineBytes {
			o.processLine(line)
		}
	}

	rem := len(o.buf) - start
	switch {
	case rem == 0:
		o.buf = o.buf[:0]
	case rem > maxSSELineBytes:
		// Drop oversized unterminated non-usage line to bound memory.
		o.buf = o.buf[:0]
	case start > 0:
		copy(o.buf, o.buf[start:])
		o.buf = o.buf[:rem]
	}
}

// Finish flushes any trailing line without a newline and returns the final Summary.
func (o *StreamObserver) Finish() Summary {
	if len(o.buf) > 0 {
		o.processLine(bytes.TrimRight(o.buf, "\r"))
		o.buf = nil
	}

	if o.endpoint == EndpointMessages && o.summary.HasUsage {
		o.summary.InputTokens = o.anthropicInput + o.anthropicCacheCreation + o.anthropicCacheRead
		o.summary.CacheReadTokens = o.anthropicCacheRead
		o.summary.OutputTokens = o.anthropicOutput
	}

	return o.summary
}

func (o *StreamObserver) markToken() {
	t := o.now()
	if o.summary.FirstTokenAt.IsZero() {
		o.summary.FirstTokenAt = t
	}

	o.summary.LastTokenAt = t
	o.tokenChunks++
}

// Progress returns the first observed token timestamp and streaming chunk count so far.
func (o *StreamObserver) Progress() (time.Time, int64) {
	return o.summary.FirstTokenAt, o.tokenChunks
}

func (o *StreamObserver) processLine(line []byte) {
	trimmed := bytes.TrimSpace(line)
	if !bytes.HasPrefix(trimmed, []byte("data:")) {
		return
	}

	payload := bytes.TrimSpace(trimmed[len("data:"):])
	if len(payload) == 0 {
		return
	}

	if bytes.Equal(payload, []byte("[DONE]")) {
		o.summary.Completed = true

		return
	}

	switch o.endpoint {
	case EndpointChatCompletions, EndpointCompletions:
		o.parseOpenAIStreamEvent(payload)
	case EndpointResponses:
		o.parseResponsesStreamEvent(payload)
	case EndpointMessages:
		o.parseAnthropicStreamEvent(payload)
	case EndpointAudioTranscriptions, EndpointImagesGenerations, EndpointImagesEdits:
		if HasError(payload) {
			o.summary.StreamError = true
		}
		if s := ParseJSONUsage(o.endpoint, payload); s.HasUsage { // only in the last event
			o.summary.HasUsage = true
			o.summary.InputTokens = s.InputTokens
			o.summary.OutputTokens = s.OutputTokens
			o.summary.Completed = true
		}
	case EndpointEmbeddings,
		EndpointCountTokens,
		EndpointAudioSpeech,
		EndpointRerank,
		EndpointSystemOne:
	}
}

type openAIUsage struct {
	PromptTokens        int64 `json:"prompt_tokens"`
	CompletionTokens    int64 `json:"completion_tokens"`
	TotalTokens         int64 `json:"total_tokens"`
	PromptTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

// outputTokens includes the thinking tokens, which Google counts only in total_tokens.
func (u *openAIUsage) outputTokens() int64 {
	return max(u.CompletionTokens, u.TotalTokens-u.PromptTokens)
}

func hasJSONError(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 &&
		!bytes.Equal(trimmed, []byte("null")) &&
		!bytes.Equal(trimmed, []byte(`""`)) &&
		!bytes.Equal(trimmed, []byte("{}"))
}

// HasError reports whether a JSON answer contains an error. OpenRouter sends one with the status 200 when a model fails
// after the start.
func HasError(body []byte) bool {
	type item struct {
		Error json.RawMessage `json:"error"`
	}
	resp := decodeAs[struct {
		item

		Choices []item `json:"choices"`
	}](body)

	return hasJSONError(resp.Error) ||
		slices.ContainsFunc(resp.Choices, func(c item) bool { return hasJSONError(c.Error) })
}

func (o *StreamObserver) parseOpenAIStreamEvent(payload []byte) {
	var ev struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			Error json.RawMessage `json:"error"`
			Text  string          `json:"text"`
			Delta *struct {
				Content          string            `json:"content"`
				Reasoning        string            `json:"reasoning"`
				ReasoningContent string            `json:"reasoning_content"`
				ToolCalls        []json.RawMessage `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
		Usage *openAIUsage `json:"usage"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}

	if hasJSONError(ev.Error) {
		o.summary.StreamError = true
	}

	for _, ch := range ev.Choices {
		if hasJSONError(ch.Error) {
			o.summary.StreamError = true
		}

		if ch.Text != "" {
			o.markToken()
		}

		if ch.Delta != nil && (ch.Delta.Content != "" || ch.Delta.Reasoning != "" ||
			ch.Delta.ReasoningContent != "" || len(ch.Delta.ToolCalls) > 0) {
			o.markToken()
		}
	}

	if ev.Usage != nil {
		o.summary.HasUsage = true
		o.summary.InputTokens = ev.Usage.PromptTokens
		o.summary.OutputTokens = ev.Usage.outputTokens()

		if ev.Usage.PromptTokensDetails != nil {
			o.summary.CacheReadTokens = ev.Usage.PromptTokensDetails.CachedTokens
		}
	}
}

type responsesUsage struct {
	InputTokens        int64 `json:"input_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
}

func (o *StreamObserver) parseResponsesStreamEvent(payload []byte) {
	var ev struct {
		Type     string          `json:"type"`
		Delta    string          `json:"delta"`
		Error    json.RawMessage `json:"error"`
		Response *struct {
			Usage *responsesUsage `json:"usage"`
			Error json.RawMessage `json:"error"`
		} `json:"response"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}

	if ev.Type == "error" || ev.Type == "response.failed" || hasJSONError(ev.Error) ||
		(ev.Response != nil && hasJSONError(ev.Response.Error)) {
		o.summary.StreamError = true
	}

	if strings.HasSuffix(ev.Type, ".delta") && ev.Delta != "" {
		o.markToken()
	}

	final := ev.Type == "response.completed" || ev.Type == "response.incomplete"
	if final {
		o.summary.Completed = true
	}

	if final && ev.Response != nil && ev.Response.Usage != nil {
		u := ev.Response.Usage
		o.summary.HasUsage = true
		o.summary.InputTokens = u.InputTokens
		o.summary.OutputTokens = u.OutputTokens

		if u.InputTokensDetails != nil {
			o.summary.CacheReadTokens = u.InputTokensDetails.CachedTokens
		}
	}
}

type anthropicUsage struct {
	InputTokens              *int64           `json:"input_tokens"`
	CacheCreationInputTokens *int64           `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64           `json:"cache_read_input_tokens"`
	OutputTokens             *int64           `json:"output_tokens"`
	Iterations               []anthropicUsage `json:"iterations"`
}

func (o *StreamObserver) mergeAnthropicUsage(u *anthropicUsage) {
	if u == nil {
		return
	}

	o.summary.HasUsage = true

	if u.InputTokens != nil {
		o.anthropicInput = *u.InputTokens
	}

	if u.CacheCreationInputTokens != nil {
		o.anthropicCacheCreation = *u.CacheCreationInputTokens
	}

	if u.CacheReadInputTokens != nil {
		o.anthropicCacheRead = *u.CacheReadInputTokens
	}

	if u.OutputTokens != nil {
		o.anthropicOutput = *u.OutputTokens
	}

	if len(u.Iterations) == 0 {
		return
	}

	// The other fields leave out some of the work, such as the compaction of a long conversation.
	o.anthropicInput, o.anthropicCacheCreation, o.anthropicCacheRead, o.anthropicOutput = 0, 0, 0, 0
	for _, it := range u.Iterations {
		o.anthropicInput += valueOf(it.InputTokens)
		o.anthropicCacheCreation += valueOf(it.CacheCreationInputTokens)
		o.anthropicCacheRead += valueOf(it.CacheReadInputTokens)
		o.anthropicOutput += valueOf(it.OutputTokens)
	}
}

func valueOf(n *int64) int64 {
	if n == nil {
		return 0
	}

	return *n
}

func (o *StreamObserver) parseAnthropicStreamEvent(payload []byte) {
	var ev struct {
		Type    string          `json:"type"`
		Error   json.RawMessage `json:"error"`
		Message *struct {
			Usage *anthropicUsage `json:"usage"`
		} `json:"message"`
		Usage *anthropicUsage `json:"usage"`
		Delta *struct {
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
		ContentBlock *struct {
			Type string `json:"type"`
		} `json:"content_block"`
	}

	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}

	if ev.Type == "error" || hasJSONError(ev.Error) {
		o.summary.StreamError = true
	}

	switch ev.Type {
	case "message_start":
		if ev.Message != nil {
			o.mergeAnthropicUsage(ev.Message.Usage)
		}
	case "content_block_start":
		if ev.ContentBlock != nil && ev.ContentBlock.Type == "tool_use" { // a tool can have no input
			o.markToken()
		}
	case "content_block_delta":
		if ev.Delta != nil && (ev.Delta.Text != "" || ev.Delta.Thinking != "" || ev.Delta.PartialJSON != "") {
			o.markToken()
		}
	case "message_delta":
		o.mergeAnthropicUsage(ev.Usage)
	case "message_stop":
		o.summary.Completed = true
	}
}

// ParseJSONUsage extracts normalized usage from a non-streaming JSON response body.
func ParseJSONUsage(endpoint Endpoint, body []byte) Summary {
	switch endpoint {
	case EndpointChatCompletions, EndpointCompletions, EndpointEmbeddings:
		var resp struct {
			Usage *openAIUsage `json:"usage"`
		}

		if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
			return Summary{}
		}

		s := Summary{
			HasUsage:     true,
			InputTokens:  resp.Usage.PromptTokens,
			OutputTokens: resp.Usage.outputTokens(),
		}
		if endpoint == EndpointEmbeddings { // there is no output, and some servers send only the total
			s.InputTokens, s.OutputTokens = max(resp.Usage.PromptTokens, resp.Usage.TotalTokens), 0
		}
		if resp.Usage.PromptTokensDetails != nil {
			s.CacheReadTokens = resp.Usage.PromptTokensDetails.CachedTokens
		}

		return s

	case EndpointResponses:
		var resp struct {
			Usage *responsesUsage `json:"usage"`
		}

		if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
			return Summary{}
		}

		s := Summary{
			HasUsage:     true,
			InputTokens:  resp.Usage.InputTokens,
			OutputTokens: resp.Usage.OutputTokens,
		}
		if resp.Usage.InputTokensDetails != nil {
			s.CacheReadTokens = resp.Usage.InputTokensDetails.CachedTokens
		}

		return s

	case EndpointMessages:
		var resp struct {
			Usage *anthropicUsage `json:"usage"`
		}

		if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
			return Summary{}
		}

		obs := NewStreamObserver(EndpointMessages, nil)
		obs.mergeAnthropicUsage(resp.Usage)

		return obs.Finish()

	case EndpointSystemOne, EndpointAudioTranscriptions, EndpointImagesGenerations, EndpointImagesEdits:
		var resp struct {
			Usage *struct {
				InputTokens  int64 `json:"input_tokens"`
				PromptTokens int64 `json:"prompt_tokens"`
				OutputTokens int64 `json:"output_tokens"`
			} `json:"usage"`
		}

		if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
			return Summary{}
		}

		inTok := resp.Usage.InputTokens
		if inTok == 0 {
			inTok = resp.Usage.PromptTokens
		}

		return Summary{
			HasUsage:     inTok+resp.Usage.OutputTokens > 0, // whisper-1 sends only the seconds of the audio
			InputTokens:  inTok,
			OutputTokens: resp.Usage.OutputTokens,
		}

	case EndpointRerank:
		var resp struct {
			Usage *struct {
				TotalTokens  int64 `json:"total_tokens"`
				PromptTokens int64 `json:"prompt_tokens"`
				InputTokens  int64 `json:"input_tokens"`
			} `json:"usage"`
		}

		if err := json.Unmarshal(body, &resp); err != nil || resp.Usage == nil {
			return Summary{}
		}

		inTok := resp.Usage.InputTokens
		if inTok == 0 {
			inTok = resp.Usage.PromptTokens
		}
		if inTok == 0 {
			inTok = resp.Usage.TotalTokens
		}

		return Summary{
			HasUsage:    true,
			InputTokens: inTok,
		}

	case EndpointCountTokens, EndpointAudioSpeech:
		return Summary{}
	}

	return Summary{}
}
