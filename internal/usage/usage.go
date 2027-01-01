package usage

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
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

// RequestMeta holds the minimal fields and byte offsets extracted from an inference POST body.
type RequestMeta struct {
	Model            string
	Stream           bool
	HasStreamOptions bool

	// Byte offsets into the original JSON body for single-allocation rewriting.
	ModelStart int
	ModelEnd   int
	CloseBrace int
	HasMembers bool

	// Raw slices (all occurrences) of routing fields inspected by OtherModelsFromMeta.
	otherModels    [][]byte
	otherFallbacks [][]byte
	otherTools     [][]byte
	otherPlugins   [][]byte
}

func newLenientDecoder(body []byte) *jsontext.Decoder {
	// bytes.NewBuffer lets jsontext parse directly from body without copying.
	// AllowDuplicateNames and AllowInvalidUTF8 preserve encoding/json v1 compatibility for
	// nested message/schema content while policy-relevant keys are checked explicitly below.
	return jsontext.NewDecoder(
		bytes.NewBuffer(body),
		jsontext.AllowDuplicateNames(true),
		jsontext.AllowInvalidUTF8(true),
	)
}

// MaxModelBytes is the maximum allowed length of a request model name.
const MaxModelBytes = 256

// ErrDuplicateModelKey is returned when a request body contains more than one
// top-level key matching "model" case-insensitively.
var ErrDuplicateModelKey = errors.New("duplicate model key")

// ErrModelTooLong is returned when a multipart model field exceeds MaxModelBytes before trimming.
var ErrModelTooLong = errors.New("model name exceeds maximum length")

// ExtractRequestMeta decodes only the exact top-level model, stream, and stream_options fields
// in a single pass, skipping large fields such as messages without copying them.
func ExtractRequestMeta(body []byte) (RequestMeta, error) {
	dec := newLenientDecoder(body)
	tok, err := dec.ReadToken()
	if err != nil {
		return RequestMeta{}, errors.New("invalid JSON request body")
	}

	if tok.Kind() != '{' {
		return RequestMeta{}, errors.New("request body must be a JSON object")
	}

	var (
		meta          RequestMeta
		modelKeyCount int
	)

	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil || keyTok.Kind() != '"' {
			return RequestMeta{}, errors.New("invalid JSON request body")
		}
		meta.HasMembers = true
		if err := readMetaField(dec, body, keyTok.String(), &meta, &modelKeyCount); err != nil {
			return RequestMeta{}, err
		}
	}

	if _, err := dec.ReadToken(); err != nil {
		return RequestMeta{}, errors.New("invalid JSON request body")
	}
	meta.CloseBrace = int(dec.InputOffset()) - 1

	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return RequestMeta{}, errors.New("invalid JSON request body")
	}

	meta.Model = strings.TrimSpace(meta.Model)

	return meta, nil
}

func readMetaField(
	dec *jsontext.Decoder,
	body []byte,
	key string,
	meta *RequestMeta,
	modelKeyCount *int,
) error {
	if strings.EqualFold(key, "model") {
		*modelKeyCount++
		if *modelKeyCount > 1 {
			return ErrDuplicateModelKey
		}
		if key != "model" {
			return skipMetaValue(dec)
		}
		raw, end, err := readMetaValue(dec)
		if err != nil {
			return err
		}
		meta.ModelStart = end - len(raw)
		meta.ModelEnd = end

		return json.Unmarshal(raw, &meta.Model)
	}

	switch key {
	case "stream":
		raw, _, err := readMetaValue(dec)
		if err != nil {
			return err
		}

		return json.Unmarshal(raw, &meta.Stream)
	case "stream_options":
		raw, _, err := readMetaValue(dec)
		if err != nil {
			return err
		}
		trimmed := bytes.TrimSpace(raw)
		meta.HasStreamOptions = len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))

		return nil
	case "models":
		return appendMetaRaw(dec, body, &meta.otherModels)
	case "fallbacks":
		return appendMetaRaw(dec, body, &meta.otherFallbacks)
	case "tools":
		return appendMetaRaw(dec, body, &meta.otherTools)
	case "plugins":
		return appendMetaRaw(dec, body, &meta.otherPlugins)
	default:
		return skipMetaValue(dec)
	}
}

func readMetaValue(dec *jsontext.Decoder) (jsontext.Value, int, error) {
	raw, err := dec.ReadValue()
	if err != nil {
		return nil, 0, errors.New("invalid JSON request body")
	}

	return raw, int(dec.InputOffset()), nil
}

func skipMetaValue(dec *jsontext.Decoder) error {
	if err := dec.SkipValue(); err != nil {
		return errors.New("invalid JSON request body")
	}

	return nil
}

func appendMetaRaw(dec *jsontext.Decoder, body []byte, dst *[][]byte) error {
	raw, end, err := readMetaValue(dec)
	if err != nil {
		return err
	}
	*dst = append(*dst, body[end-len(raw):end])

	return nil
}

// toolModelFields are the tools of OpenRouter which can run any model when this parameter is missing. For an advisor,
// the main model picks one, so the prompt can ask for any.
var toolModelFields = map[string]string{
	"openrouter:advisor":          "model",
	"openrouter:fusion":           "analysis_models",
	"openrouter:image_generation": "model",
}

const maxToolNestingDepth = 16

// OtherModels returns the models which a provider can run for a request besides the one in "model": the ones for the
// case that the first one fails, and the ones of the tools and plugins which run at the provider. It returns an error
// when a tool does not name its model.
func OtherModels(body []byte) ([]string, error) {
	meta, err := ExtractRequestMeta(body)
	if err != nil {
		return nil, nil //nolint:nilerr // invalid JSON is handled by the main request parser
	}

	return OtherModelsFromMeta(&meta)
}

// OtherModelsFromMeta inspects the routing fields already captured by ExtractRequestMeta without rescanning body.
func OtherModelsFromMeta(meta *RequestMeta) ([]string, error) {
	if meta == nil ||
		(len(meta.otherModels) == 0 && len(meta.otherFallbacks) == 0 &&
			len(meta.otherTools) == 0 && len(meta.otherPlugins) == 0) {
		return nil, nil
	}

	var (
		names []string
		err   error
	)
	addStrings := func(raw []byte) {
		names = append(names, extractModelStrings(raw)...)
	}

	for _, raw := range meta.otherModels {
		addStrings(raw)
	}

	var queue [][]byte
	for _, list := range [][][]byte{meta.otherFallbacks, meta.otherTools, meta.otherPlugins} {
		for _, raw := range list {
			queue = append(queue, splitJSONArray(raw)...)
		}
	}
	for depth := 0; len(queue) > 0; depth++ {
		if depth >= maxToolNestingDepth {
			return names, errors.New("tool nesting exceeds maximum depth")
		}
		var next [][]byte
		for _, raw := range queue {
			inner, itemErr := inspectToolItem(raw, addStrings)
			if itemErr != nil {
				err = itemErr
			}
			next = append(next, inner...)
		}
		queue = next
	}

	return names, err
}

func inspectToolItem(raw []byte, addStrings func([]byte)) ([][]byte, error) {
	var (
		types     []string
		paramObjs [][]byte
		inner     [][]byte
	)
	walkObjectFields(raw, func(k string, v []byte) {
		switch k {
		case "type":
			if s, ok := decodeString(v); ok {
				types = append(types, s)
			}
		case "model", "analysis_models":
			addStrings(v)
		case "parameters":
			paramObjs = append(paramObjs, v)
		}
	})

	type paramCheck struct {
		models   [][]byte
		analysis [][]byte
	}
	checks := make([]paramCheck, 0, len(paramObjs))
	for _, pRaw := range paramObjs {
		var pc paramCheck
		walkObjectFields(pRaw, func(k string, v []byte) {
			switch k {
			case "model":
				addStrings(v)
				pc.models = append(pc.models, v)
			case "analysis_models":
				addStrings(v)
				pc.analysis = append(pc.analysis, v)
			case "tools":
				inner = append(inner, splitJSONArray(v)...)
			}
		})
		checks = append(checks, pc)
	}

	var err error
	for _, tool := range types {
		field := toolModelFields[tool]
		if field == "" {
			continue
		}
		valid := len(checks) > 0
		for _, pc := range checks {
			if !validToolModelField(field, pc.models, pc.analysis) {
				valid = false

				break
			}
		}
		if !valid {
			err = fmt.Errorf("the tool %s needs %q in its parameters", tool, field)
		}
	}

	return inner, err
}

func validToolModelField(field string, paramModels, paramAnalysis [][]byte) bool {
	if field == "model" {
		return allValidValues(paramModels, isNonBlankString)
	}

	return allValidValues(paramAnalysis, isNonBlankStringArray)
}

func allValidValues(vals [][]byte, check func([]byte) bool) bool {
	if len(vals) == 0 {
		return false
	}
	for _, v := range vals {
		if !check(v) {
			return false
		}
	}

	return true
}

func walkObjectFields(raw []byte, fn func(key string, val []byte)) {
	dec := newLenientDecoder(raw)
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return
	}
	for dec.PeekKind() != '}' {
		keyTok, err := dec.ReadToken()
		if err != nil || keyTok.Kind() != '"' {
			return
		}
		key := keyTok.String()
		val, err := dec.ReadValue()
		if err != nil {
			return
		}
		end := int(dec.InputOffset())
		fn(key, raw[end-len(val):end])
	}
}

func splitJSONArray(raw []byte) [][]byte {
	dec := newLenientDecoder(raw)
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '[' {
		return nil
	}
	var out [][]byte
	for dec.PeekKind() != ']' {
		val, err := dec.ReadValue()
		if err != nil {
			return out
		}
		end := int(dec.InputOffset())
		out = append(out, raw[end-len(val):end])
	}

	return out
}

func decodeString(raw []byte) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return "", false
	}

	return s, true
}

func isNonBlankString(raw []byte) bool {
	s, ok := decodeString(raw)

	return ok && strings.TrimSpace(s) != ""
}

func isNonBlankStringArray(raw []byte) bool {
	var list []string
	if json.Unmarshal(raw, &list) != nil || len(list) == 0 {
		return false
	}
	for _, s := range list {
		if strings.TrimSpace(s) == "" {
			return false
		}
	}

	return true
}

// extractModelStrings collects non-empty model strings from either a JSON string or a JSON array of strings.
func extractModelStrings(raw []byte) []string {
	if s, ok := decodeString(raw); ok {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			return []string{trimmed}
		}

		return nil
	}
	elems := splitJSONArray(raw)
	if len(elems) == 0 {
		return nil
	}
	var out []string
	for _, el := range elems {
		if s, ok := decodeString(el); ok {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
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

const streamOptionsSnippet = `"stream_options":{"include_usage":true}`

// RewriteRequest rewrites the top-level "model" field and/or splices stream_options into body in one allocation,
// using the byte offsets already recorded by ExtractRequestMeta without rescanning the JSON body.
func RewriteRequest(body []byte, meta *RequestMeta, newModel string, spliceStreamOptions bool) []byte {
	replaceModel := newModel != "" && meta != nil && meta.ModelEnd > meta.ModelStart && meta.ModelEnd <= len(body)
	splice := spliceStreamOptions && meta != nil && meta.CloseBrace > 0 && meta.CloseBrace < len(body)
	if !replaceModel && !splice {
		return body
	}

	var encodedModel []byte
	if replaceModel {
		var err error
		encodedModel, err = json.Marshal(newModel)
		if err != nil {
			replaceModel = false
		}
	}
	if !replaceModel && !splice {
		return body
	}

	extra := 0
	if replaceModel {
		extra += len(encodedModel) - (meta.ModelEnd - meta.ModelStart)
	}
	if splice {
		extra += len(streamOptionsSnippet) + 1
	}

	out := make([]byte, 0, max(len(body)+extra, 0))
	pos := 0
	if replaceModel {
		out = append(out, body[:meta.ModelStart]...)
		out = append(out, encodedModel...)
		pos = meta.ModelEnd
	}
	if splice {
		out = append(out, body[pos:meta.CloseBrace]...)
		if meta.HasMembers {
			out = append(out, ',')
		}
		out = append(out, streamOptionsSnippet...)
		pos = meta.CloseBrace
	}
	out = append(out, body[pos:]...)

	return out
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
	scanned     int  // bytes in buf already checked for '\n'
	discarding  bool // skipping remainder of an oversized line until '\n'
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

const (
	maxSSELineBytes      = 4 << 20  // 4 MiB
	maxRetainedSSEBufCap = 64 << 10 // 64 KiB
)

// Feed ingests raw bytes written to the downstream client and processes complete SSE lines.
func (o *StreamObserver) Feed(chunk []byte) {
	if len(chunk) == 0 {
		return
	}

	if o.discarding {
		idx := bytes.IndexByte(chunk, '\n')
		if idx < 0 {
			return
		}
		o.discarding = false
		chunk = chunk[idx+1:]
		if len(chunk) == 0 {
			return
		}
	}

	// Fast path: when no partial line is buffered, slice complete lines directly from chunk without copying.
	if len(o.buf) == 0 {
		start := 0
		for {
			idx := bytes.IndexByte(chunk[start:], '\n')
			if idx < 0 {
				break
			}
			line := bytes.TrimRight(chunk[start:start+idx], "\r")
			start += idx + 1
			if len(line) <= maxSSELineBytes {
				o.processLine(line)
			}
		}
		rem := chunk[start:]
		if len(rem) > maxSSELineBytes {
			o.discarding = true
			return
		}
		if len(rem) > 0 {
			o.buf = append(o.buf, rem...)
			o.scanned = len(o.buf)
		}

		return
	}

	o.buf = append(o.buf, chunk...)

	start := 0
	searchFrom := o.scanned
	for {
		idx := bytes.IndexByte(o.buf[searchFrom:], '\n')
		if idx < 0 {
			break
		}
		nl := searchFrom + idx
		line := bytes.TrimRight(o.buf[start:nl], "\r")
		start = nl + 1
		searchFrom = start
		if len(line) <= maxSSELineBytes {
			o.processLine(line)
		}
	}

	rem := len(o.buf) - start
	switch {
	case rem == 0:
		if cap(o.buf) > maxRetainedSSEBufCap {
			o.buf = nil
		} else {
			o.buf = o.buf[:0]
		}
		o.scanned = 0
	case rem > maxSSELineBytes:
		// Drop oversized unterminated line and skip until the next newline.
		o.buf = nil
		o.scanned = 0
		o.discarding = true
	case start > 0:
		copy(o.buf, o.buf[start:])
		o.buf = o.buf[:rem]
		o.scanned = rem
	default:
		o.scanned = len(o.buf)
	}
}

// Finish flushes any trailing line without a newline and returns the final Summary.
func (o *StreamObserver) Finish() Summary {
	if !o.discarding && len(o.buf) > 0 {
		o.processLine(bytes.TrimRight(o.buf, "\r"))
		o.buf = nil
		o.scanned = 0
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
	if !bytes.Contains(body, []byte(`"error"`)) {
		return false
	}

	var found bool
	walkTopLevelKeys(body, func(key string, val []byte) bool {
		switch key {
		case "error":
			if hasJSONError(val) {
				found = true

				return false
			}
		case "choices":
			for _, choice := range splitJSONArray(val) {
				walkObjectFields(choice, func(k string, v []byte) {
					if k == "error" && hasJSONError(v) {
						found = true
					}
				})
				if found {
					return false
				}
			}
		}

		return true
	})

	return found
}

// walkTopLevelKeys scans a top-level JSON object using SkipValue for fields the caller ignores, avoiding
// full-document unmarshaling on multi-megabyte JSON responses. It reports whether the full document was
// structurally valid through the closing brace and EOF.
func walkTopLevelKeys(body []byte, fn func(key string, val []byte) bool) bool {
	dec := newLenientDecoder(body)
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return false
	}
	for dec.PeekKind() != '}' {
		var keyTok jsontext.Token
		keyTok, err = dec.ReadToken()
		if err != nil || keyTok.Kind() != '"' {
			return false
		}
		key := keyTok.String()
		switch key {
		case "error", "choices", "usage":
			var val jsontext.Value
			val, err = dec.ReadValue()
			if err != nil {
				return false
			}
			end := int(dec.InputOffset())
			if !fn(key, body[end-len(val):end]) {
				return false
			}
		default:
			if err = dec.SkipValue(); err != nil {
				return false
			}
		}
	}
	if _, err = dec.ReadToken(); err != nil {
		return false
	}
	_, err = dec.ReadToken()

	return errors.Is(err, io.EOF)
}

func extractTopLevelUsage(body []byte) []byte {
	var raw []byte
	if !walkTopLevelKeys(body, func(key string, val []byte) bool {
		if key == "usage" {
			raw = val
		}

		return true
	}) {
		return nil
	}

	return raw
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
	if endpoint == EndpointCountTokens || endpoint == EndpointAudioSpeech || !bytes.Contains(body, []byte(`"usage"`)) {
		return Summary{}
	}

	rawUsage := extractTopLevelUsage(body)
	if len(rawUsage) == 0 {
		return Summary{}
	}

	switch endpoint {
	case EndpointChatCompletions, EndpointCompletions, EndpointEmbeddings:
		return parseOpenAIUsage(endpoint, rawUsage)
	case EndpointResponses:
		return parseResponsesUsage(rawUsage)
	case EndpointMessages:
		var u *anthropicUsage
		if err := json.Unmarshal(rawUsage, &u); err != nil || u == nil {
			return Summary{}
		}
		obs := NewStreamObserver(EndpointMessages, nil)
		obs.mergeAnthropicUsage(u)

		return obs.Finish()
	case EndpointSystemOne, EndpointAudioTranscriptions, EndpointImagesGenerations, EndpointImagesEdits:
		return parseGenericUsage(rawUsage)
	case EndpointRerank:
		return parseRerankUsage(rawUsage)
	case EndpointCountTokens, EndpointAudioSpeech:
		return Summary{}
	}

	return Summary{}
}

func parseOpenAIUsage(endpoint Endpoint, rawUsage []byte) Summary {
	var u *openAIUsage
	if err := json.Unmarshal(rawUsage, &u); err != nil || u == nil {
		return Summary{}
	}

	s := Summary{
		HasUsage:     true,
		InputTokens:  u.PromptTokens,
		OutputTokens: u.outputTokens(),
	}
	if endpoint == EndpointEmbeddings { // there is no output, and some servers send only the total
		s.InputTokens, s.OutputTokens = max(u.PromptTokens, u.TotalTokens), 0
	}
	if u.PromptTokensDetails != nil {
		s.CacheReadTokens = u.PromptTokensDetails.CachedTokens
	}

	return s
}

func parseResponsesUsage(rawUsage []byte) Summary {
	var u *responsesUsage
	if err := json.Unmarshal(rawUsage, &u); err != nil || u == nil {
		return Summary{}
	}

	s := Summary{
		HasUsage:     true,
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
	}
	if u.InputTokensDetails != nil {
		s.CacheReadTokens = u.InputTokensDetails.CachedTokens
	}

	return s
}

func parseGenericUsage(rawUsage []byte) Summary {
	var u *struct {
		InputTokens  int64 `json:"input_tokens"`
		PromptTokens int64 `json:"prompt_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	}
	if err := json.Unmarshal(rawUsage, &u); err != nil || u == nil {
		return Summary{}
	}

	inTok := u.InputTokens
	if inTok == 0 {
		inTok = u.PromptTokens
	}

	return Summary{
		HasUsage:     inTok+u.OutputTokens > 0, // whisper-1 sends only the seconds of the audio
		InputTokens:  inTok,
		OutputTokens: u.OutputTokens,
	}
}

func parseRerankUsage(rawUsage []byte) Summary {
	var u *struct {
		TotalTokens  int64 `json:"total_tokens"`
		PromptTokens int64 `json:"prompt_tokens"`
		InputTokens  int64 `json:"input_tokens"`
	}
	if err := json.Unmarshal(rawUsage, &u); err != nil || u == nil {
		return Summary{}
	}

	inTok := u.InputTokens
	if inTok == 0 {
		inTok = u.PromptTokens
	}
	if inTok == 0 {
		inTok = u.TotalTokens
	}

	return Summary{
		HasUsage:    true,
		InputTokens: inTok,
	}
}
