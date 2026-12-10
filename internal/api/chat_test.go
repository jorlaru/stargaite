package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jorlaru/stargaite/internal/config"
	"github.com/jorlaru/stargaite/internal/domain"
	"github.com/jorlaru/stargaite/tests/mockprovider"
)

// apply applies a YAML configuration and returns the tokens it issued.
func (f *fixture) apply(t *testing.T, yaml string) map[string]string {
	t.Helper()
	w := call(f.admin, "Bearer "+adminKey, http.MethodPost, "/admin/v1/apply", []byte(yaml))
	var res config.Result
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &res) != nil {
		t.Fatalf("apply: %d %s", w.Code, w.Body)
	}
	return res.Secrets
}

// chat sends a chat completion with a client token and the headers a client
// may send, none of which may reach the provider (PAR-14).
func (f *fixture) chat(authorization, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	if authorization != "" {
		r.Header.Set("Authorization", authorization)
	}
	r.Header.Set("X-Custom", "client-header")
	r.Header.Set("Traceparent", "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01")
	r.Header.Set("X-Stargaite-Target", "forged")
	w := httptest.NewRecorder()
	f.data.ServeHTTP(w, r)
	return w
}

func chatBody(alias, extra string) string {
	return `{"model":"` + alias + `","messages":[{"role":"user","content":"hi"}]` + extra + `}`
}

const mockReply = `{"id":"chatcmpl-mock","object":"chat.completion","created":0,"model":"mock",` +
	`"choices":[{"index":0,"message":{"role":"assistant","content":"mock reply"},"finish_reason":"stop"}],` +
	`"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`

const chatConfig = `version: 1
providers:
  mock: { protocol: openai, base_url: MOCK, api_key_env: MOCK_KEY, billing: none, allow_private_network: true }
  off: { protocol: openai, base_url: "http://127.0.0.1:1", api_key_env: MISSING_KEY, billing: none, allow_private_network: true }
  anth: { protocol: anthropic, base_url: "http://127.0.0.1:1", api_key_env: ANTH_KEY, billing: none, allow_private_network: true }
targets:
  mock/up-1: { kind: chat, reasoning: { dialect: reasoning_effort, levels: [low, medium, high], can_disable: true } }
  mock/up-2: { kind: chat }
  mock/up-3: { kind: chat, capabilities: { tools: false } }
  off/m: { kind: chat }
  anth/m: { kind: chat }
  mock/emb: { kind: embeddings }
models:
  fast: { targets: [mock/up-1], reasoning: { effort: high, mode: default }, max_output_tokens: 500 }
  forced: { targets: [mock/up-1], reasoning: { effort: high, mode: forced } }
  plain: { targets: [mock/up-2] }
  rules: { targets: [mock/up-2], params: { enable_search: forward, x_drop: drop } }
  notools: { targets: [mock/up-3] }
  mixed: { targets: [mock/up-3, mock/up-2] }
  anth: { targets: [anth/m], max_output_tokens: 100 }
  off: { targets: [off/m] }
  emb: { targets: [mock/emb] }
keys:
  agent: { models: [fast, forced, plain, rules, notools, mixed, anth, off, emb] }
  other: { models: [plain] }
  none: { models: [] }
`

// TestChatHeaders runs chat completions through the data plane against the
// mock provider: the PAR-9 header matrix (AC-12), the refusals in the order
// of the steps with no provider called (AC-06, AC-08, AC-11), the four
// combinations of client effort and alias mode (AC-14), the alias's cap
// (AC-10), the static selection of the next target (AC-11), the provider's
// errors as section 15 gives them, and the exact bytes the provider got.
func TestChatHeaders(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	tokens := f.apply(t, strings.Replace(chatConfig, "MOCK", srv.URL, 1))
	tools := `,"tools":[{"type":"function","function":{"name":"f"}}]`
	echo := []byte(`{"error":{"message":"bad key ` + planted + `MOCK_KEY","code":"` + planted + `MOCK_KEY"}}`)

	for _, tc := range []struct {
		name, key, body string
		step            *mockprovider.Step
		status          int
		code, param     string
		target          string // PAR-9 values; "" for absent
		effort, changed string
		upstream        string // the body the provider got; "" when it was not called
		message         string // a part of the error message, when it matters
	}{
		{name: "no key", body: chatBody("plain", ""), status: 401, code: "invalid_api_key"},
		{name: "the admin key", key: "admin", body: chatBody("plain", ""), status: 401, code: "invalid_api_key"},
		{name: "a key with no alias", key: "none", body: chatBody("plain", ""), status: 403, code: "model_not_allowed"},
		{name: "an alias the key does not list", key: "other", body: chatBody("fast", ""), status: 403, code: "model_not_allowed"},
		{name: "unknown alias", key: "agent", body: chatBody("nope", ""), status: 404, code: "model_not_found"},
		{name: "unknown alias of 100 KB", key: "agent", body: chatBody(strings.Repeat("x", 100<<10), ""), status: 404, code: "model_not_found"},
		{name: "no model", key: "agent", body: `{"messages":[{"role":"user","content":"hi"}]}`, status: 400, code: "invalid_request", param: "model"},
		{name: "model not a string", key: "agent", body: `{"model":1,"messages":[]}`, status: 400, code: "invalid_request", param: "model"},
		{name: "not JSON", key: "agent", body: `{"model":`, status: 400, code: "invalid_request"},
		{name: "repeated key", key: "agent", body: `{"model":"plain","model":"plain","messages":[]}`, status: 400, code: "invalid_request", param: "model"},
		{name: "unknown parameter", key: "agent", body: chatBody("plain", `,"enable_search":true`), status: 400, code: "unknown_parameter", param: "enable_search"},
		{name: "effort off the scale", key: "agent", body: chatBody("fast", `,"reasoning_effort":"default"`), status: 400, code: "invalid_reasoning_effort", param: "reasoning_effort"},
		{name: "cap above the alias's", key: "agent", body: chatBody("fast", `,"max_tokens":501`), status: 422, code: "max_output_tokens_exceeded", param: "max_tokens"},
		{name: "no target serves the endpoint", key: "agent", body: chatBody("emb", ""), status: 422, code: "endpoint_not_supported"},
		{name: "no target takes tools", key: "agent", body: chatBody("notools", tools), status: 422, code: "capability_mismatch", param: "tools"},
		{name: "credential unresolved", key: "agent", body: chatBody("off", ""), status: 503, code: "no_target_available"},

		{name: "alias effort and cap added", key: "agent", body: chatBody("fast", ""), status: 200, target: "mock/up-1", effort: "high",
			changed: "max_tokens:added,reasoning_effort:added", upstream: chatBody("up-1", `,"max_tokens":500,"reasoning_effort":"high"`)},
		{name: "client effort in default mode", key: "agent", body: chatBody("fast", `,"reasoning_effort":"low","max_tokens":20`), status: 200, target: "mock/up-1",
			effort: "low", upstream: chatBody("up-1", `,"reasoning_effort":"low","max_tokens":20`)},
		{name: "alias effort in forced mode", key: "agent", body: chatBody("forced", ""), status: 200, target: "mock/up-1", effort: "high",
			changed: "reasoning_effort:added", upstream: chatBody("up-1", `,"reasoning_effort":"high"`)},
		{name: "client effort replaced in forced mode", key: "agent", body: chatBody("forced", `,"reasoning_effort":"low"`), status: 200, target: "mock/up-1",
			effort: "high", changed: "reasoning_effort:forced", upstream: chatBody("up-1", `,"reasoning_effort":"high"`)},
		{name: "nothing changed", key: "agent", body: chatBody("plain", ""), status: 200, target: "mock/up-2", upstream: chatBody("up-2", "")},
		{name: "forward and drop rules", key: "agent", body: chatBody("rules", `,"enable_search":true,"x_drop":1`), status: 200, target: "mock/up-2",
			changed: "enable_search:forwarded,x_drop:dropped", upstream: chatBody("up-2", `,"enable_search":true`)},
		{name: "the next target takes tools", key: "agent", body: chatBody("mixed", tools), status: 200, target: "mock/up-2", upstream: chatBody("up-2", tools)},

		{name: "provider 400", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 400, Body: []byte(`{"error":{"message":"bad thing"}}`)},
			status: 400, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", ""), message: "bad thing"},
		{name: "provider 404", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 404, Body: []byte(`{"error":{"message":"no model up-2"}}`)},
			status: 502, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", ""), message: "the provider answered 404"},
		{name: "provider 422", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 422, Body: []byte(`{"error":{"message":"too long","type":"invalid_request_error","param":"messages"}}`)},
			status: 422, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", ""), message: "too long"},
		{name: "provider 429 naming the account", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 429, Header: http.Header{"Retry-After": {"3"}},
			Body: []byte(`{"error":{"message":"Rate limit reached in organization org-operator: Limit 30000","type":"requests","code":"rate_limit_exceeded"}}`)},
			status: 429, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", ""), message: "the provider answered 429"},
		{name: "provider 401 echoing the credential", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 401, Body: echo},
			status: 502, code: "upstream_auth_error", target: "mock/up-2", upstream: chatBody("up-2", ""), message: "the provider refused the operator's credential"},
		{name: "provider 403", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 403, Body: echo},
			status: 502, code: "upstream_auth_error", target: "mock/up-2", upstream: chatBody("up-2", "")},
		{name: "provider 500", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 500, Body: echo}, status: 502, code: "upstream_error",
			target: "mock/up-2", upstream: chatBody("up-2", ""), message: "the provider answered 500"},
		{name: "provider redirect", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Status: 302, Header: http.Header{"Location": {srv.URL + "/v1/messages"}}},
			status: 502, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", "")},
		{name: "provider 200 that is not JSON", key: "agent", body: chatBody("plain", ""), step: &mockprovider.Step{Body: []byte("oops")},
			status: 502, code: "upstream_error", target: "mock/up-2", upstream: chatBody("up-2", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.step != nil {
				mock.Script(*tc.step)
			}
			before := len(mock.Calls())
			auth := ""
			switch tc.key {
			case "":
			case "admin":
				auth = "Bearer " + adminKey
			default:
				auth = "Bearer " + tokens[tc.key]
			}
			w := f.chat(auth, tc.body)
			h := w.Header()
			if w.Code != tc.status || h.Get(domain.RequestIDHeader) == "" || h.Get("Content-Type") != "application/json" {
				t.Fatalf("status %d, headers %v: %s", w.Code, h, w.Body)
			}
			if trace := h.Get(traceHeader); (tc.status != 401) != regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(trace) {
				t.Errorf("trace id %q", trace)
			}
			if h.Get(targetHeader) != tc.target || h.Get(effortHeader) != tc.effort || h.Get(changedHeader) != tc.changed {
				t.Errorf("target %q effort %q changed %q", h.Get(targetHeader), h.Get(effortHeader), h.Get(changedHeader))
			}
			if want := map[bool]string{true: "3"}[tc.status == 429]; h.Get("Retry-After") != want {
				t.Errorf("Retry-After %q", h.Get("Retry-After"))
			}
			for name, v := range h {
				if strings.Contains(name+strings.Join(v, ""), planted) {
					t.Errorf("the credential reached the client in %s", name)
				}
			}
			if strings.Contains(w.Body.String(), planted) {
				t.Error("the credential reached the client")
			}
			if tc.status == 200 {
				if w.Body.String() != mockReply {
					t.Errorf("body %s", w.Body)
				}
			} else {
				var env struct{ Error domain.Error }
				want := domain.NewError(tc.code, "")
				if tc.code == "upstream_error" {
					want = domain.UpstreamError(tc.status, "", "")
				}
				if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error.Code != tc.code || env.Error.Type != want.Type ||
					env.Error.Param != tc.param || !strings.Contains(env.Error.Message, tc.message) {
					t.Errorf("envelope %s", w.Body)
				}
			}
			calls := mock.Calls()[before:]
			if tc.upstream == "" {
				if len(calls) != 0 {
					t.Errorf("the provider was called: %+v", calls)
				}
				return
			}
			if len(calls) != 1 {
				t.Fatalf("%d calls", len(calls))
			}
			c := calls[0]
			if c.Method != http.MethodPost || c.Path != "/chat/completions" || string(c.Body) != tc.upstream {
				t.Errorf("call %s %s %s", c.Method, c.Path, c.Body)
			}
			if c.Header.Get("Authorization") != "Bearer "+planted+"MOCK_KEY" || c.Header.Get("X-Custom") != "" || c.Header.Get("Traceparent") != "" ||
				c.Header.Get("X-Stargaite-Target") != "" || c.Header.Get("Content-Type") != "application/json" {
				t.Errorf("provider headers %v", c.Header)
			}
		})
	}

	// OPS-9: JSON lines with the request id, never a credential or a token;
	// one attempt line per call, one request line per authenticated request.
	log := f.log.String()
	for _, secret := range []string{planted, tokens["agent"], tokens["other"], tokens["none"], adminKey} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q", secret)
		}
	}
	// The operator's refusals (404, 401, 403) leave one WARN within the
	// limiter's window, with the status alone; each of them and each
	// transient fault (429, 500) leaves the provider's text, redacted, on its
	// attempt line (phase-5 design C45). The client's 400 and 422 texts reach
	// the client, not the attempt line.
	var attempts, requests, refused int
	var texts []string
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		var l struct {
			Msg, RequestID, TraceID, Key, Message string
			Status                                int
			ProviderMessage                       string `json:"provider_message"`
		}
		if err := json.Unmarshal([]byte(strings.ReplaceAll(line, "_id", "ID")), &l); err != nil || l.RequestID == "" || len(line) > 2000 {
			t.Errorf("log line %s", line)
		}
		switch l.Msg {
		case "attempt":
			attempts++
			if l.ProviderMessage != "" {
				texts = append(texts, strconv.Itoa(l.Status)+" "+l.ProviderMessage)
			}
		case "request":
			requests++
		case "provider refused the target":
			refused++
			if l.Status != 404 || strings.Contains(line, "no model") {
				t.Errorf("refusal line %s", line)
			}
		}
	}
	if calls := len(mock.Calls()); attempts != calls || requests != 30 || refused != 1 {
		t.Errorf("%d attempt lines for %d calls, %d request lines, %d refusal lines", attempts, calls, requests, refused)
	}
	if want := []string{"404 no model up-2", "429 Rate limit reached in organization org-operator: Limit 30000",
		"401 bad key [redacted]", "403 bad key [redacted]", "500 bad key [redacted]"}; !slices.Equal(texts, want) {
		t.Errorf("provider texts on the attempt lines %q", texts)
	}
	if !strings.Contains(log, `"msg":"attempt"`) || !strings.Contains(log, `"usage":{"input":1,"cache_read":0,"cache_write":0,"output":2}`) ||
		!strings.Contains(log, `"provider_type":"requests","provider_code":"rate_limit_exceeded","provider_param":""`) ||
		!strings.Contains(log, `"provider_type":"invalid_request_error","provider_code":"","provider_param":"messages"`) ||
		!strings.Contains(log, `"response_model":"mock","finish_reason":"stop"`) || !strings.Contains(log, `"alias":"fast","attempts":1,"status":200`) {
		t.Errorf("log %s", log)
	}
}

// TestProviderKnowledge runs provider and target rules end to end (PAR-2,
// PAR-4, PAR-12, phase-5 design C43): a provider forward reaches the provider
// byte for byte and is listed, and a target drop removes a member, with no
// alias rule; a target of a provider that never declared the key is skipped
// for it; an alias none of whose targets declares it answers 400 with no
// call; a provider drop on a contractual key is refused, naming the
// capability to declare false instead.
func TestProviderKnowledge(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	config := strings.ReplaceAll(`version: 1
providers:
  router: { protocol: openai, base_url: MOCK, billing: none, allow_private_network: true, params: { provider: forward } }
  local: { protocol: openai, base_url: MOCK, billing: none, allow_private_network: true }
targets:
  router/m: { kind: chat, params: { temperature: drop } }
  local/m: { kind: chat }
models:
  routed: { targets: [router/m] }
  second: { targets: [local/m, router/m] }
  plain: { targets: [local/m] }
keys:
  agent: { models: ["*"] }
`, "MOCK", srv.URL)
	tokens := f.apply(t, config)
	auth := "Bearer " + tokens["agent"]
	const extra = `,"provider":{"order":["a", "b"]},"temperature":0.5`
	for _, tc := range []struct {
		alias, target, changed, upstream string
		status                           int
	}{
		{"routed", "router/m", "provider:forwarded,temperature:dropped", chatBody("m", `,"provider":{"order":["a", "b"]}`), 200},
		{"second", "router/m", "provider:forwarded,temperature:dropped", chatBody("m", `,"provider":{"order":["a", "b"]}`), 200},
		{"plain", "", "", "", 400},
	} {
		before := len(mock.Calls())
		w := f.chat(auth, chatBody(tc.alias, extra))
		h, calls := w.Header(), mock.Calls()[before:]
		if w.Code != tc.status || h.Get(targetHeader) != tc.target || h.Get(changedHeader) != tc.changed {
			t.Errorf("%s: %d target %q changed %q: %s", tc.alias, w.Code, h.Get(targetHeader), h.Get(changedHeader), w.Body)
		}
		switch {
		case tc.upstream == "" && (len(calls) != 0 || !strings.Contains(w.Body.String(), `"param":"provider","code":"unknown_parameter"`)):
			t.Errorf("%s: %d calls: %s", tc.alias, len(calls), w.Body)
		case tc.upstream != "" && (len(calls) != 1 || string(calls[0].Body) != tc.upstream):
			t.Errorf("%s: calls %+v", tc.alias, calls)
		}
	}

	w := call(f.admin, "Bearer "+adminKey, http.MethodPost, "/admin/v1/apply",
		[]byte(strings.Replace(config, "params: { provider: forward }", "params: { tools: drop }", 1)))
	if w.Code == http.StatusOK || !strings.Contains(w.Body.String(), "capabilities.tools") {
		t.Errorf("a provider drop on tools: %d %s", w.Code, w.Body)
	}
}

// TestRefusalLine: the request line of a refused request names the parameter
// at fault (OPS-9); a served one names none; the client's 400 is unchanged.
func TestRefusalLine(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	tokens := f.apply(t, strings.Replace(chatConfig, "MOCK", srv.URL, 1))
	auth := "Bearer " + tokens["agent"]
	for _, tc := range []struct {
		body, param, answer string
	}{
		{chatBody("plain", `,"x_other":1`), "x_other",
			`{"error":{"message":"Unknown parameter: 'x_other'.","type":"invalid_request_error","param":"x_other","code":"unknown_parameter"}}`},
		{chatBody("notools", `,"tools":[{"type":"function","function":{"name":"f"}}]`), "tools", ""},
		{chatBody("plain", ""), "", mockReply},
	} {
		w := f.chat(auth, tc.body)
		if tc.answer != "" && strings.TrimSpace(w.Body.String()) != tc.answer {
			t.Errorf("answer %s, want %s", w.Body, tc.answer)
		}
		type requestLine struct {
			Msg       string
			Param     *string
			RequestID string `json:"request_id"`
		}
		var line requestLine
		for _, l := range strings.Split(strings.TrimSpace(f.log.String()), "\n") {
			if err := json.Unmarshal([]byte(l), &line); err == nil && line.Msg == "request" && line.RequestID == w.Header().Get(domain.RequestIDHeader) {
				break
			}
			line = requestLine{}
		}
		switch {
		case line.Msg == "":
			t.Errorf("%s: no request line", tc.body)
		case tc.param == "" && line.Param != nil, tc.param != "" && (line.Param == nil || *line.Param != tc.param):
			t.Errorf("%s: param %v, want %q", tc.body, line.Param, tc.param)
		}
	}
}

// TestChatLimits: a body over max_body_bytes is 413 before anything else is
// read (LIM-6), and a 2xx over max_response_bytes is 502 (RES-4).
func TestChatLimits(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	tokens := f.apply(t, strings.Replace(`version: 1
settings: { max_body_bytes: 300, max_response_bytes: 100 }
providers:
  mock: { protocol: openai, base_url: MOCK, billing: none, allow_private_network: true }
models:
  plain: { targets: [mock/up] }
targets:
  mock/up: { kind: chat }
keys:
  agent: { models: [plain] }
`, "MOCK", srv.URL, 1))
	auth := "Bearer " + tokens["agent"]
	w := f.chat(auth, chatBody("plain", `,"user":"`+strings.Repeat("x", 300)+`"`))
	if w.Code != http.StatusRequestEntityTooLarge || !strings.Contains(w.Body.String(), `"code":"request_too_large"`) || len(mock.Calls()) != 0 {
		t.Errorf("large body: %d %s", w.Code, w.Body)
	}
	w = f.chat(auth, chatBody("plain", ""))
	if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), `"code":"upstream_error"`) || w.Header().Get(targetHeader) != "mock/up" {
		t.Errorf("large response: %d %s", w.Code, w.Body)
	}
	// A provider without a credential gets no Authorization header.
	if calls := mock.Calls(); len(calls) != 1 || calls[0].Header.Values("Authorization") != nil {
		t.Errorf("calls %+v", calls)
	}
}

// TestChatTimers: the connect timer covers the TLS handshake and the total
// timer the whole call (RES-3), each answered 504 upstream_timeout; a refused
// dial and a body cut while it is read are 502 upstream_error. Durations are
// milliseconds.
func TestChatTimers(t *testing.T) {
	f := newFixture(t)
	// A peer that accepts and never answers the TLS handshake.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }() // when the listener closes
		}
	}()
	released := make(chan struct{}, 1)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a closed connection only once the body is read
		<-r.Context().Done()
		released <- struct{}{}
	}))
	t.Cleanup(slow.Close)
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte(`{"choices":[`))
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(cut.Close)
	// Nothing listens on port 1, and no test running alongside is ever handed
	// it, as it could be a port closed a moment ago.
	const refused = "127.0.0.1:1"

	tokens := f.apply(t, `version: 1
settings: { timeouts: { connect_ms: 100, total_ms: 400 } }
providers:
  silent: { protocol: openai, base_url: "https://`+silent.Addr().String()+`", billing: none, allow_private_network: true }
  slow: { protocol: openai, base_url: "`+slow.URL+`", billing: none, allow_private_network: true }
  cut: { protocol: openai, base_url: "`+cut.URL+`", billing: none, allow_private_network: true }
  refused: { protocol: openai, base_url: "http://`+refused+`", billing: none, allow_private_network: true }
targets:
  silent/m: { kind: chat }
  slow/m: { kind: chat }
  cut/m: { kind: chat }
  refused/m: { kind: chat }
models:
  silent: { targets: [silent/m] }
  slow: { targets: [slow/m] }
  cut: { targets: [cut/m] }
  refused: { targets: [refused/m] }
keys:
  agent: { models: ["*"] }
`)
	for _, tc := range []struct {
		alias, code, message string
		within               time.Duration
	}{
		{"silent", "upstream_timeout", "connect timeout", 350 * time.Millisecond},
		{"slow", "upstream_timeout", "total timeout", 2 * time.Second},
		{"cut", "upstream_error", "the provider call failed", 2 * time.Second},
		{"refused", "upstream_error", "the provider call failed", 2 * time.Second},
	} {
		start := time.Now()
		w := f.chat("Bearer "+tokens["agent"], chatBody(tc.alias, ""))
		var env struct{ Error domain.Error }
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error.Code != tc.code || w.Code != domain.NewError(tc.code, "").Status ||
			!strings.Contains(env.Error.Message, tc.message) || w.Header().Get(targetHeader) != tc.alias+"/m" {
			t.Errorf("%s: %d %s", tc.alias, w.Code, w.Body)
		}
		if d := time.Since(start); d > tc.within || tc.alias == "slow" && d < 400*time.Millisecond {
			t.Errorf("%s: answered after %v", tc.alias, d)
		}
	}
	select {
	case <-released: // the total timer cancelled the provider's request
	case <-time.After(2 * time.Second):
		t.Error("the slow provider's request was not cancelled")
	}
	if log := f.log.String(); !strings.Contains(log, `"target":"silent/m","status":0`) || !strings.Contains(log, `"cause":"connect timeout"`) ||
		!strings.Contains(log, `"cause":"total timeout"`) {
		t.Errorf("log %s", log)
	}
}

// TestProviderTimers: a provider's own timers bound the calls to its targets,
// each one it does not declare being the setting's (RES-3, phase-5 design
// C44), each of the four on the wire: a first byte or an answer later than
// the setting's timer but within the provider's is served, and a provider's
// connect timer far below the setting's fires first. Clearing its last timer
// leaves no timeouts block to export.
func TestProviderTimers(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	// A peer that accepts and never answers the TLS handshake.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Close() })
	go func() {
		for {
			c, err := silent.Accept()
			if err != nil {
				return
			}
			defer func() { _ = c.Close() }() // when the listener closes
		}
	}()
	tokens := f.apply(t, strings.NewReplacer("MOCK", srv.URL, "SILENT", silent.Addr().String()).Replace(`version: 1
settings: { timeouts: { first_byte_ms: 300, total_ms: 300, stream_idle_ms: 300 } }
providers:
  slow: { protocol: openai, base_url: MOCK, billing: none, allow_private_network: true, timeouts: { connect_ms: 1500, first_byte_ms: 2500, total_ms: 2000, stream_idle_ms: 2000 } }
  plain: { protocol: openai, base_url: MOCK, billing: none, allow_private_network: true }
  deaf: { protocol: openai, base_url: "https://SILENT", billing: none, allow_private_network: true, timeouts: { connect_ms: 100 } }
targets:
  slow/m: { kind: chat }
  plain/m: { kind: chat }
  deaf/m: { kind: chat }
models:
  slow: { targets: [slow/m] }
  plain: { targets: [plain/m] }
  deaf: { targets: [deaf/m] }
keys:
  agent: { models: ["*"] }
`))
	providers := f.cfg.Snapshot().Providers
	if got, want := providers["slow"].Timeouts, (domain.Timeouts{ConnectMS: 1500, FirstByteMS: 2500, StreamIdleMS: 2000, TotalMS: 2000}); got != want {
		t.Errorf("slow's timers: %+v, want %+v", got, want)
	}
	if got, want := providers["plain"].Timeouts, (domain.Timeouts{ConnectMS: domain.DefaultConnectMS, FirstByteMS: 300, StreamIdleMS: 300, TotalMS: 300}); got != want {
		t.Errorf("control: plain's timers: %+v, want %+v", got, want)
	}
	late := mockprovider.Step{Body: []byte(mockReply), Delay: 600 * time.Millisecond}
	paused := mockprovider.Step{Chunks: sse(chunk("a"), chunk("b"), "[DONE]"), Gap: 600 * time.Millisecond}
	lateStream := mockprovider.Step{Chunks: sse(chunk("a"), "[DONE]"), Delay: 600 * time.Millisecond}
	for _, tc := range []struct {
		name, alias, extra string
		step               mockprovider.Step
		status             int
		done               bool   // the answer holds the whole reply
		says               string // in the answer, when not ""
		within             time.Duration
	}{
		{"an answer at 600 ms under the provider's 2000 ms", "slow", "", late, 200, true, "", 2 * time.Second},
		{"a pause of 600 ms under the provider's 2000 ms", "slow", `,"stream":true`, paused, 200, true, "", 3 * time.Second},
		// A regression guard (phase-5 design C52), these two rows: they pass on
		// bc85529 and fail when call reads the setting's first_byte_ms or
		// connect_ms instead of the provider's.
		{"a first byte at 600 ms under the provider's 2500 ms", "slow", `,"stream":true`, lateStream, 200, true, "", 3 * time.Second},
		{"a connect timer of 100 ms under the setting's default 5000 ms", "deaf", "", mockprovider.Step{}, 504, false, "connect timeout", 1 * time.Second},
		{"control: the setting's 300 ms without a block", "plain", "", late, 504, false, "total timeout", 550 * time.Millisecond},
		{"control: the setting's pause without a block", "plain", `,"stream":true`, paused, 200, false, "", 3 * time.Second},
		{"control: the setting's first byte without a block", "plain", `,"stream":true`, lateStream, 504, false, "first byte timeout", 550 * time.Millisecond},
	} {
		if tc.alias != "deaf" { // deaf's call never reaches the mock
			mock.Script(tc.step)
		}
		start := time.Now()
		w := f.chat("Bearer "+tokens["agent"], chatBody(tc.alias, tc.extra))
		done := strings.Contains(w.Body.String(), "mock reply") || strings.Contains(w.Body.String(), "[DONE]")
		if w.Code != tc.status || done != tc.done || !strings.Contains(w.Body.String(), tc.says) {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if d := time.Since(start); d > tc.within {
			t.Errorf("%s: answered after %v", tc.name, d)
		}
	}

	for _, patch := range []string{`{"timeouts":{"connect_ms":null,"first_byte_ms":null}}`, `{"timeouts":{"total_ms":null}}`, `{"timeouts":{"stream_idle_ms":null}}`} {
		if w := call(f.admin, "Bearer "+adminKey, http.MethodPatch, "/admin/v1/providers/slow", []byte(patch)); w.Code != http.StatusOK {
			t.Fatalf("providers set %s: %d %s", patch, w.Code, w.Body)
		}
	}
	var doc struct {
		Providers map[string]map[string]json.RawMessage
	}
	w := call(f.admin, "Bearer "+adminKey, http.MethodGet, "/admin/v1/export?format=json", nil)
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil || doc.Providers["slow"] == nil || doc.Providers["slow"]["timeouts"] != nil {
		t.Errorf("export after the last timer is cleared: %s", w.Body)
	}
}

// TestSDKRequests is AC-01 for synchronous requests: request bytes recorded
// from the OpenAI Python SDK 3.50.0 and Node SDK 7.56.0 (testdata/*.http, with
// their headers) reach the provider with only the alias's edits, and the
// answer holds every field the SDKs' ChatCompletion requires.
func TestSDKRequests(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	tokens := f.apply(t, strings.Replace(chatConfig, "MOCK", srv.URL, 1))
	for _, name := range []string{"python-sync", "python-sync-tools", "node-sync", "node-sync-tools"} {
		raw, err := os.ReadFile("testdata/openai-" + name + ".http")
		if err != nil {
			t.Fatal(err)
		}
		recorded, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(recorded.Body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(recorded.Method, recorded.URL.Path, bytes.NewReader(body))
		r.Header = recorded.Header.Clone()
		r.Header.Set("Authorization", "Bearer "+tokens["agent"])
		w := httptest.NewRecorder()
		f.data.ServeHTTP(w, r)

		var got struct {
			ID, Object, Model *string
			Created           *int64
			Choices           []struct {
				Index        *int
				FinishReason *string `json:"finish_reason"`
				Message      *struct{ Role *string }
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got.ID == nil || got.Object == nil || *got.Object != "chat.completion" ||
			got.Model == nil || got.Created == nil || len(got.Choices) == 0 || got.Choices[0].Index == nil || got.Choices[0].FinishReason == nil ||
			got.Choices[0].Message == nil || got.Choices[0].Message.Role == nil {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		want := strings.Replace(strings.TrimSuffix(string(body), "}"), `"model":"fast"`, `"model":"up-1"`, 1) + `,"max_tokens":500,"reasoning_effort":"high"}`
		if calls := mock.Calls(); len(calls) == 0 || string(calls[len(calls)-1].Body) != want || calls[len(calls)-1].Header.Get("X-Stainless-Lang") != "" {
			t.Errorf("%s: the provider got %+v", name, calls)
		}
	}
}

const anthropicConfig = `version: 1
providers:
  mock: { protocol: openai, base_url: MOCK, api_key_env: MOCK_KEY, billing: none, allow_private_network: true }
  anth: { protocol: anthropic, base_url: MOCK, api_key_env: ANTH_KEY, billing: none, allow_private_network: true }
targets:
  anth/claude-up: { kind: chat, inline_think_tags: true, reasoning: { dialect: adaptive_effort, levels: [low, medium, high], can_disable: true } }
  anth/notools: { kind: chat, capabilities: { tools: false } }
  mock/up-2: { kind: chat }
models:
  claude: { targets: [anth/claude-up], reasoning: { effort: high, mode: default }, max_output_tokens: 500 }
  both: { targets: [anth/claude-up, mock/up-2], max_output_tokens: 500 }
  notools: { targets: [anth/notools], params: { mcp_servers: forward }, max_output_tokens: 500 }
keys:
  agent: { models: ["*"] }
`

// TestChatAnthropic is AC-20 for synchronous requests and AC-19 on a text
// block: the OpenAI SDK requests recorded for AC-01 (testdata/*.http), sent
// to an alias whose target speaks the anthropic protocol, reach the provider
// as a Messages body at /v1/messages with x-api-key and the pinned
// anthropic-version, and the Messages answer comes back as a chat completion
// with the fields the SDKs require: the text without its think tags, the tool
// calls with their arguments as a JSON string, the finish reason and the
// usage mapped. The attempt line keeps the provider's own stop_reason and
// records the removal. Provider errors keep the section 15 statuses; a
// stream is served by the anthropic target (TestChatAnthropicStream). An
// mcp_servers that a rule forwards uses tools, as on /v1/messages (PAR-4).
func TestChatAnthropic(t *testing.T) {
	f := newFixture(t)
	mock := mockprovider.New()
	srv := httptest.NewServer(mock)
	t.Cleanup(srv.Close)
	tokens := f.apply(t, strings.ReplaceAll(anthropicConfig, "base_url: MOCK", "base_url: "+srv.URL))
	auth := "Bearer " + tokens["agent"]
	const reply = `{"id":"msg_01","type":"message","role":"assistant","model":"claude-up-2026","content":[` +
		`{"type":"thinking","thinking":"The user wants weather.","signature":"c2ln"},` +
		`{"type":"text","text":"<think>call the tool</think>Let me check."},` +
		`{"type":"tool_use","id":"toolu_01","name":"get_weather","input":{"city":"Paris"}}],` +
		`"stop_reason":"tool_use","stop_sequence":null,` +
		`"usage":{"input_tokens":20,"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"output_tokens":30}}`

	for _, name := range []string{"python-sync-tools", "node-sync-tools"} {
		raw, err := os.ReadFile("testdata/openai-" + name + ".http")
		if err != nil {
			t.Fatal(err)
		}
		recorded, err := http.ReadRequest(bufio.NewReader(bytes.NewReader(raw)))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(recorded.Body)
		if err != nil {
			t.Fatal(err)
		}
		body = bytes.Replace(body, []byte(`"model":"fast"`), []byte(`"model":"claude"`), 1)
		r := httptest.NewRequest(recorded.Method, recorded.URL.Path, bytes.NewReader(body))
		r.Header = recorded.Header.Clone()
		r.Header.Set("Authorization", auth)
		r.Header.Set("Anthropic-Version", "2026-10-21") // only /v1/messages forwards it (PAR-14)
		mock.Script(mockprovider.Step{Header: http.Header{"Content-Type": {"application/json"}}, Body: []byte(reply)})
		before := len(mock.Calls())
		w := httptest.NewRecorder()
		f.data.ServeHTTP(w, r)

		calls := mock.Calls()[before:]
		const want = `{"model":"claude-up","messages":[{"role":"user","content":"What is the weather in Paris?"}],` +
			`"tools":[{"name":"get_weather","description":"Current weather","input_schema":{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}}],` +
			`"max_tokens":500,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}}`
		if len(calls) != 1 || calls[0].Path != "/v1/messages" || string(calls[0].Body) != want {
			t.Fatalf("%s: the provider got %+v", name, calls)
		}
		h := calls[0].Header
		if h.Get("X-Api-Key") != planted+"ANTH_KEY" || h.Values("Authorization") != nil || h.Get("Anthropic-Version") != "2023-06-01" ||
			h.Get("Content-Type") != "application/json" || h.Get("X-Stainless-Lang") != "" {
			t.Errorf("%s: provider headers %v", name, h)
		}
		if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Header().Get(targetHeader) != "anth/claude-up" ||
			w.Header().Get(changedHeader) != "protocol:translated,max_tokens:added,output_config.effort:added" || w.Header().Get(effortHeader) != "high" {
			t.Errorf("%s: %d %v %s", name, w.Code, w.Header(), w.Body)
		}
		var got struct {
			ID, Object, Model *string
			Created           *int64
			Choices           []struct {
				Index        *int
				FinishReason *string `json:"finish_reason"`
				Message      *struct {
					Role, Content *string
					ToolCalls     []struct {
						ID, Type *string
						Function struct{ Name, Arguments string }
					} `json:"tool_calls"`
				}
			}
			Usage struct {
				Prompt     int64 `json:"prompt_tokens"`
				Completion int64 `json:"completion_tokens"`
				Total      int64 `json:"total_tokens"`
				Details    struct {
					Cached int64 `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || *got.ID != "msg_01" || *got.Object != "chat.completion" || *got.Model != "claude-up-2026" ||
			*got.Created != testNow/1000 || len(got.Choices) != 1 || *got.Choices[0].Index != 0 ||
			*got.Choices[0].FinishReason != "tool_calls" {
			t.Fatalf("%s: %v %s", name, err, w.Body)
		}
		m := got.Choices[0].Message
		if *m.Role != "assistant" || *m.Content != "Let me check." || len(m.ToolCalls) != 1 || *m.ToolCalls[0].ID != "toolu_01" || *m.ToolCalls[0].Type != "function" ||
			m.ToolCalls[0].Function.Name != "get_weather" || m.ToolCalls[0].Function.Arguments != `{"city":"Paris"}` ||
			got.Usage.Prompt != 125 || got.Usage.Completion != 30 || got.Usage.Total != 155 || got.Usage.Details.Cached != 100 {
			t.Errorf("%s: %s", name, w.Body)
		}
	}
	if log := f.log.String(); !strings.Contains(log, `"response_model":"claude-up-2026","finish_reason":"tool_use","usage":{"input":125,"cache_read":100,"cache_write":5,"output":30},`+
		`"visible_bytes":13,"tool_calls":1,"stripped":true`) {
		t.Errorf("log %s", log)
	}

	const mcp = `,"mcp_servers":[{"type":"url","url":"https://mcp.example.com/sse","name":"x"}]`
	for _, tc := range []struct {
		name, alias, extra string
		step               *mockprovider.Step
		status             int
		code, param        string
		message, target    string
		path               string // the route the provider got; "" when it was not called
	}{
		{"the mock's default answer", "claude", "", nil, 200, "", "", "", "anth/claude-up", "/v1/messages"},
		{"provider 400 in the Anthropic envelope", "claude", "", &mockprovider.Step{Status: 400,
			Body: []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: too large"},"request_id":"req_1"}`)},
			400, "upstream_error", "", "max_tokens: too large", "anth/claude-up", "/v1/messages"},
		{"provider 529", "claude", "", &mockprovider.Step{Status: 529, Body: []byte(`{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)},
			502, "upstream_error", "", "the provider answered 529", "anth/claude-up", "/v1/messages"},
		{"provider 401", "claude", "", &mockprovider.Step{Status: 401, Body: []byte(`{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)},
			502, "upstream_auth_error", "", "", "anth/claude-up", "/v1/messages"},
		{"a 200 that is not a Messages answer", "claude", "", &mockprovider.Step{Body: []byte(`{"choices":[]}`)},
			502, "upstream_error", "", "not usable", "anth/claude-up", "/v1/messages"},
		{"no equivalent", "claude", `,"seed":1`, nil, 422, "unsupported_parameter", "seed", "", "", ""},
		{"n above 1", "claude", `,"n":2`, nil, 422, "unsupported_parameter", "n", "", "", ""},
		{"json_object", "claude", `,"response_format":{"type":"json_object"}`, nil, 422, "unsupported_parameter", "response_format", "", "", ""},
		{"the OpenAI SDK's off values", "claude", `,"frequency_penalty":0,"presence_penalty":0,"service_tier":"auto","logit_bias":{}`, nil, 200, "", "", "", "anth/claude-up", "/v1/messages"},
		{"untranslatable content", "claude", `,"messages":[{"role":"user","name":"ann","content":"hi"}]`, nil, 422, "unsupported_parameter", "messages[0].name", "", "", ""},
		{"a stream toward the anthropic target", "claude", `,"stream":true`, nil, 200, "", "", "", "anth/claude-up", "/v1/messages"},
		{"a stream toward the first of both protocols", "both", `,"stream":true`, nil, 200, "", "", "", "anth/claude-up", "/v1/messages"},
		// mcp_servers that a rule lets into the Messages body uses tools (PAR-4).
		{"mcp_servers toward a target without tools", "notools", mcp, nil, 422, "capability_mismatch", "tools", "", "", ""},
		{"control: no mcp_servers toward a target without tools", "notools", "", nil, 200, "", "", "", "anth/notools", "/v1/messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.step != nil {
				mock.Script(*tc.step)
			}
			before := len(mock.Calls())
			body := chatBody(tc.alias, tc.extra)
			if strings.HasPrefix(tc.extra, `,"messages"`) {
				body = `{"model":"` + tc.alias + `"` + tc.extra + `}`
			}
			w := f.chat(auth, body)
			calls := mock.Calls()[before:]
			if w.Code != tc.status || w.Header().Get(targetHeader) != tc.target || (tc.path == "") != (len(calls) == 0) || len(calls) > 1 ||
				len(calls) == 1 && calls[0].Path != tc.path || strings.Contains(w.Body.String(), planted) {
				t.Fatalf("%d %v %s; calls %+v", w.Code, w.Header(), w.Body, calls)
			}
			if tc.status == 200 {
				if !strings.Contains(w.Body.String(), "mock") {
					t.Errorf("body %s", w.Body)
				}
				return
			}
			var env struct{ Error domain.Error }
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || env.Error.Code != tc.code || env.Error.Param != tc.param || !strings.Contains(env.Error.Message, tc.message) {
				t.Errorf("envelope %s", w.Body)
			}
		})
	}

	// Control: the same mcp_servers on /v1/messages, where the reference
	// knows it, skips the same target.
	before := len(mock.Calls())
	w := f.messages(`{"model":"notools","max_tokens":10,"messages":[{"role":"user","content":"hi"}]`+mcp+`}`, "X-Api-Key", tokens["agent"])
	if w.Code != http.StatusUnprocessableEntity || w.Header().Get(errorCodeHeader) != "capability_mismatch" || len(mock.Calls()) != before {
		t.Errorf("mcp_servers on /v1/messages: %d %v %s", w.Code, w.Header(), w.Body)
	}

	// cache_control on a text part reaches the provider on its block, so
	// prompt caching works through chat (phase-5 design C46).
	before = len(mock.Calls())
	w = f.chat(auth, `{"model":"claude","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`)
	calls := mock.Calls()[before:]
	const sent = `"messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]`
	if w.Code != http.StatusOK || len(calls) != 1 || !strings.Contains(string(calls[0].Body), sent) {
		t.Errorf("cache_control: %d %s; calls %+v", w.Code, w.Body, calls)
	}
}
