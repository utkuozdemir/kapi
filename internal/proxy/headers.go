package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

// maxProblemBytes is enough for the error of an upstream.
const maxProblemBytes = 64 << 10 // 64 KiB

// requestHeaders are the headers of a client which an upstream gets. The others can contain the identity of the user or
// addresses in the local network.
var requestHeaders = []string{
	"Accept", "Anthropic-Beta", "Anthropic-Version", "Content-Type", "Openai-Beta", "X-Request-Id",
}

// responseHeaders are the headers of an upstream which clients get. The others can tell something about the account at
// a provider, such as its name or its limits.
var responseHeaders = []string{
	"Cache-Control", "Content-Disposition", "Content-Encoding", "Content-Length", "Content-Type",
	"Request-Id", "Retry-After", "Retry-After-Ms", "X-Request-Id", "X-Should-Retry",
}

func copySelectedHeaders(dst, src http.Header, names []string) {
	for _, name := range names {
		if vals := src.Values(name); len(vals) > 0 {
			dst[name] = slices.Clone(vals)
		}
	}
}

// upstreamProblem is an error which only an admin can solve, usually about the account of kapi at the upstream. With
// the answer of the upstream, clients would think that their own API key is wrong.
type upstreamProblem struct {
	status   int
	code     string
	client   string // the text for the client
	admin    string // the text for admins
	canRetry bool
}

func accountProblem(admin string) *upstreamProblem {
	return &upstreamProblem{
		status: http.StatusBadGateway,
		code:   "upstream_account_error",
		client: "the upstream of this model does not accept requests from kapi, ask the admin",
		admin:  admin,
	}
}

func rateLimitProblem(resp *http.Response) *upstreamProblem {
	return &upstreamProblem{
		status:   http.StatusTooManyRequests,
		code:     "upstream_rate_limit",
		client:   "the upstream of this model gets too many requests, try again later",
		admin:    "The upstream limits the requests of kapi.",
		canRetry: resp.Header.Get("X-Should-Retry") != "false", // false when the request itself is above the limit
	}
}

// accountErrors are parts of the texts with which providers answer 400 or 404 because of the account. They are long,
// because an error about the request can repeat any word of the request.
var accountErrors = []string{
	"api key not valid", "api key expired", "api_key_invalid", "enable billing", // Google
	"credit balance is too low",                                        // Anthropic
	"billing_hard_limit_reached", "your organization must be verified", // OpenAI
}

// problemOf returns nil when the error is about the request itself. The text of the upstream is never used, because it
// can contain a part of the API key.
func problemOf(t *upstreamTarget, resp *http.Response, body []byte) *upstreamProblem {
	status := resp.StatusCode
	text := strings.ToLower(string(body))
	switch {
	case status >= 300 && status < 400:
		if to, err := resp.Location(); err == nil {
			return accountProblem(
				"The upstream redirects to " + to.Scheme + "://" + to.Host + to.Path + ". Use the new address.",
			)
		}

		return accountProblem("The upstream redirects to another address.")
	case status == http.StatusUnauthorized && t.cfg.APIKey == "":
		return accountProblem("The upstream needs an API key.")
	case status == http.StatusUnauthorized:
		return accountProblem("The upstream does not accept the API key.")
	case status == http.StatusPaymentRequired && resp.Header.Get("Retry-After") != "":
		// OpenRouter reserves credit for running requests, so there is enough again when they are done.
		return rateLimitProblem(resp)
	case status == http.StatusPaymentRequired:
		return accountProblem("The account at the provider has no credit left.")
	case status == http.StatusForbidden:
		return &upstreamProblem{
			status: http.StatusBadGateway,
			code:   "upstream_refused",
			client: "the upstream of this model refused the request",
			admin:  "The upstream refused the request. The API key may not do this, or the content is not allowed.",
		}
	case status == http.StatusTooManyRequests && // OpenAI
		(strings.Contains(text, "insufficient_quota") || strings.Contains(text, "billing_hard_limit_reached")):
		return accountProblem("The account at the provider has no credit left.")
	case status == http.StatusTooManyRequests:
		return rateLimitProblem(resp)
	case t.hasAccount() && (status == http.StatusBadRequest || status == http.StatusNotFound):
		if slices.ContainsFunc(accountErrors, func(s string) bool { return strings.Contains(text, s) }) {
			return accountProblem("The provider reports a problem with the account or its API key.")
		}
	}

	return nil
}

// withoutAccountID removes the ID of the account which OpenRouter adds to an error.
func withoutAccountID(body []byte) []byte {
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil || fields["user_id"] == nil {
		return body
	}
	delete(fields, "user_id")

	return jsonOf(fields)
}

// memoryErrors are the codes with which oMLX refuses a request that can work when no other model is in use. A model
// which does not fit gets a 507 without a code.
var memoryErrors = []string{"prefill_memory_exceeded", "prefill_memory_aborted", "decode_memory_exceeded"}

// isMemoryFull leaves the response as it was.
func isMemoryFull(t *upstreamTarget, resp *http.Response) bool {
	if slices.Contains(t.cfg.RetryOnStatus, resp.StatusCode) {
		return true
	}
	if resp.StatusCode < http.StatusBadRequest {
		return false
	}

	return slices.Contains(memoryErrors, errorCode(peekBody(resp)))
}

// errorCode returns the code of an error in the OpenAI format. oMLX sends it in the Anthropic format too.
func errorCode(body []byte) string {
	var parsed struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}

	return parsed.Error.Code
}

type peekedBody struct {
	io.Reader
	io.Closer

	start []byte
}

// peekBody returns the start of the body, which can still be read in full afterwards.
func peekBody(resp *http.Response) []byte {
	if pb, ok := resp.Body.(*peekedBody); ok {
		return pb.start
	}
	start, _ := io.ReadAll(io.LimitReader(resp.Body, maxProblemBytes))
	resp.Body = &peekedBody{
		Reader: io.MultiReader(bytes.NewReader(start), resp.Body),
		Closer: resp.Body,
		start:  start,
	}

	return start
}

// findUpstreamProblem leaves the response as it was when it returns nil.
func findUpstreamProblem(t *upstreamTarget, resp *http.Response) *upstreamProblem {
	var start []byte
	if t.hasAccount() && resp.StatusCode >= http.StatusBadRequest {
		start = peekBody(resp)
	}

	return problemOf(t, resp, start)
}
