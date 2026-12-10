package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jorlaru/stargaite/internal/config"
	"github.com/jorlaru/stargaite/internal/domain"
	"github.com/jorlaru/stargaite/internal/transport"
)

// TestCauseOf: of a provider's error body only the error object's type, code
// and param are kept, each an enum or a name: OpenAI's, Anthropic's,
// Google's status as the type with its numeric code, one inside a top-level
// array, an indexed param; a numeric status is no type; a value with a space or over 64 characters is dropped, the message
// is never read, and a body that is not an error object in JSON, cut short
// included, has none.
func TestCauseOf(t *testing.T) {
	long := strings.Repeat("a", 65)
	for _, c := range []struct {
		body string
		want *domain.ProviderCause
	}{
		{`{"error":{"message":"key sk-SECRET","type":"invalid_request_error","param":"max_tokens","code":"unsupported_value"}}`,
			&domain.ProviderCause{Type: "invalid_request_error", Code: "unsupported_value", Param: "max_tokens"}},
		{`{"type":"error","error":{"type":"not_found_error","message":"model: x"}}`, &domain.ProviderCause{Type: "not_found_error"}},
		{`{"error":{"code":400,"message":"bad","status":"INVALID_ARGUMENT"}}`, &domain.ProviderCause{Type: "INVALID_ARGUMENT", Code: "400"}},
		{`[{"error":{"code":429,"message":"quota","status":"RESOURCE_EXHAUSTED"}}]`, &domain.ProviderCause{Type: "RESOURCE_EXHAUSTED", Code: "429"}},
		{`{"error":{"message":"org-SECRET123","type":"org-SECRET123 is over","code":"` + long + `","param":null}}`, nil},
		{`{"error":{"message":"org-SECRET123","type":"x","code":"` + long[:64] + `"}}`, &domain.ProviderCause{Type: "x", Code: long[:64]}},
		{`{"error":{"message":"m","type":"invalid_request_error","param":"messages[0].role","code":"invalid_value"}}`,
			&domain.ProviderCause{Type: "invalid_request_error", Code: "invalid_value", Param: "messages[0].role"}},
		{`{"error":{"message":"m","type":null,"param":"prompt","code":"content_filter","status":400}}`,
			&domain.ProviderCause{Code: "content_filter", Param: "prompt"}},
		{`{"error":{"message":"org-SECRET123"}}`, nil},
		{`{"error":{"message":"m","type":"invalid_request_error","code":"some`, nil},
		{`{"error":"org-SECRET123"}`, nil},
		{`Bad Gateway`, nil},
		{``, nil},
	} {
		got := causeOf([]byte(c.body))
		if (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%s: got %+v, want %+v", c.body, got, c.want)
		}
	}
}

// TestSettleCause: settle keeps the cause of a non-2xx body and of an error
// in place of an answer (a 200 body, as OpenRouter sends one), and keeps none
// when the provider echoes its credential in a type, code or param, plainly
// or JSON-escaped (SEC-5).
func TestSettleCause(t *testing.T) {
	const credential = "sk-planted-credential"
	for _, c := range []struct {
		status int
		body   string
		relay  error
		want   *domain.ProviderCause
	}{
		{401, `{"error":{"message":"bad key","type":"invalid_request_error","code":"invalid_api_key"}}`, nil,
			&domain.ProviderCause{Type: "invalid_request_error", Code: "invalid_api_key"}},
		{200, `{"error":{"message":"Provider returned error","code":429,"type":"rate_limit_error"}}`, &domain.ProviderError{Status: 429, Message: "Provider returned error"},
			&domain.ProviderCause{Type: "rate_limit_error", Code: "429"}},
		{401, `{"error":{"message":"bad key","type":"invalid_request_error","code":"` + credential + `"}}`, nil, nil},
		{401, `{"error":{"message":"bad key","type":"key:` + credential + `"}}`, nil, nil},
		{401, `{"error":{"message":"bad key","param":"sk\u002dplanted-credential"}}`, nil, nil},
		{200, `{"error":{"message":"bad key","code":"` + credential + `"}}`, &domain.ProviderError{Status: 401}, nil},
	} {
		a := &attempt{status: c.status, target: &config.Target{Provider: &config.Provider{Credential: transport.NewSecret(credential)}}}
		settle(context.Background(), a, false, http.Header{}, []byte(c.body), nil, c.relay)
		if got := a.provider; (got == nil) != (c.want == nil) || got != nil && *got != *c.want {
			t.Errorf("%d %s: got %+v, want %+v", c.status, c.body, got, c.want)
		}
	}
}
