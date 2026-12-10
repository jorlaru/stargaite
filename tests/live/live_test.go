package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jorlaru/stargaite/internal/presets"
	"github.com/jorlaru/stargaite/tests/mockprovider"
)

// env is a getenv over vars only, so no variable of the test's own
// environment, a key least of all, reaches the run.
func env(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func read(t *testing.T, file string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// TestPlan: by default every preset that is not local, the calls stated;
// names deduplicated, local ones skipped and not counted; 19 names, a default
// of 19 once the catalog grows, or a name not in the catalog refused with
// nothing written to $GITHUB_OUTPUT, so no preset job runs.
func TestPlan(t *testing.T) {
	hosted := 0
	for _, p := range presets.Catalog {
		if !local(p) {
			hosted++
		}
	}
	if hosted > maxPresets {
		t.Fatalf("%d presets are not local, the cap is %d: the default would be refused", hosted, maxPresets)
	}
	var all []string
	for _, p := range presets.Catalog {
		all = append(all, p.Name)
	}
	for _, c := range []struct {
		name, presets string
		code, count   int
		stated        string
		grow          int // hosted presets added to the catalog for the case
	}{
		{"default", "", 0, hosted, fmt.Sprintf("Presets selected: %d. At most 3 × %d = %d calls,", hosted, hosted, 3*hosted), 0},
		{"chosen", "openai, ollama tei openai", 0, 1, "Presets selected: 1. At most 3 × 1 = 3 calls,", 0},
		{"only local", "ollama", 0, 0, "Presets selected: 0. At most 3 × 0 = 0 calls,", 0},
		{"19", strings.Join(append(all, "openai"), " "), 1, -1, "", 0},
		{"default of 19", "", 1, -1, "", maxPresets + 1 - hosted},
		{"unknown", "openai $(id)", 2, -1, "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.grow > 0 {
				catalog := presets.Catalog
				t.Cleanup(func() { presets.Catalog = catalog })
				presets.Catalog = slices.Clone(catalog)
				openai, _ := find("openai")
				for i := range c.grow {
					openai.Name = fmt.Sprint("grown", i)
					presets.Catalog = append(presets.Catalog, openai)
				}
			}
			dir := t.TempDir()
			summary, output := filepath.Join(dir, "summary"), filepath.Join(dir, "output")
			var stdout bytes.Buffer
			code := run(context.Background(), []string{"plan"}, env(map[string]string{
				"PRESETS": c.presets, "GITHUB_STEP_SUMMARY": summary, "GITHUB_OUTPUT": output,
			}), &stdout)
			if code != c.code {
				t.Fatalf("exit %d, want %d: %s", code, c.code, stdout.String())
			}
			if c.count < 0 {
				if read(t, output) != "" || read(t, summary) != "" || !strings.HasPrefix(stdout.String(), "refused: ") {
					t.Errorf("refused, yet wrote %q, stated %q and printed %q", read(t, output), read(t, summary), stdout.String())
				}
				return
			}
			if s := read(t, summary); !strings.HasPrefix(s, c.stated) || strings.Contains(c.presets, "ollama") != strings.Contains(s, "| ollama | - | - | - | skipped: local |") {
				t.Errorf("summary %q", s)
			}
			var matrix []struct{ Preset, Env string }
			lines := strings.Split(read(t, output), "\n")
			if len(lines) != 3 || json.Unmarshal([]byte(strings.TrimPrefix(lines[0], "matrix=")), &matrix) != nil ||
				len(matrix) != c.count || lines[1] != fmt.Sprint("count=", c.count) {
				t.Fatalf("output %q", lines)
			}
			for _, e := range matrix {
				if p, ok := find(e.Preset); !ok || local(p) || e.Env != strings.ToUpper(e.Preset) {
					t.Errorf("matrix entry %+v", e)
				}
			}
		})
	}
}

// TestNoSecrets: with no key every preset is skipped, local ones whatever
// they are given, and none starts a process: the binaries do not exist.
func TestNoSecrets(t *testing.T) {
	for _, p := range presets.Catalog {
		dir := t.TempDir()
		summary := filepath.Join(dir, "summary")
		vars := map[string]string{"LIVE_PRESET": p.Name, "LIVE_MODEL": "some-model", "GITHUB_STEP_SUMMARY": summary}
		if local(p) {
			vars["LIVE_KEY"] = "a-key"
		}
		var stdout bytes.Buffer
		missing := filepath.Join(dir, "missing")
		if code := run(context.Background(), []string{"preset", "-stargaite", missing, "-contract", missing}, env(vars), &stdout); code != 0 {
			t.Errorf("%s: exit %d: %s", p.Name, code, stdout.String())
		}
		s := read(t, summary)
		if !strings.HasPrefix(s, p.Name+": 0 calls, skipped: ") || !strings.Contains(s, "| "+p.Name+" | some-model | - | - | skipped: ") {
			t.Errorf("%s: summary %q", p.Name, s)
		}
	}
	// With a key, a preset without its model, and dashscope without a base
	// URL, are skipped too.
	for _, c := range []struct {
		vars map[string]string
		want string
	}{
		{map[string]string{"LIVE_PRESET": "openai", "LIVE_KEY": "a-key"}, "| openai | - | - | - | skipped: no variable STARGAITE_LIVE_OPENAI_MODEL |"},
		{map[string]string{"LIVE_PRESET": "dashscope", "LIVE_KEY": "a-key", "LIVE_MODEL": "some-model"},
			"| dashscope | some-model | - | - | skipped: no fixed base URL and no variable STARGAITE_LIVE_DASHSCOPE_BASE_URL |"},
	} {
		dir := t.TempDir()
		missing, summary := filepath.Join(dir, "missing"), filepath.Join(dir, "summary")
		c.vars["GITHUB_STEP_SUMMARY"] = summary
		var stdout bytes.Buffer
		if code := run(context.Background(), []string{"preset", "-stargaite", missing, "-contract", missing}, env(c.vars), &stdout); code != 0 ||
			!strings.Contains(read(t, summary), c.want) {
			t.Errorf("%v: exit %d, summary %q", c.vars, code, read(t, summary))
		}
	}
}

// TestOut: say, state and a table print the key nowhere, in standard output
// or the summary.
func TestOut(t *testing.T) {
	const key = "k3y-0123"
	summary := filepath.Join(t.TempDir(), "summary")
	var stdout bytes.Buffer
	o := out{stdout: &stdout, summary: summary, key: key}
	o.say("say %s\n", key)
	if err := errors.Join(o.state("state %s\n", key), o.table(row{preset: "openai", model: key})); err != nil {
		t.Fatal(err)
	}
	s := read(t, summary)
	if strings.Contains(stdout.String(), key) || strings.Contains(s, key) ||
		strings.Count(stdout.String(), "[redacted]") != 3 || strings.Count(s, "[redacted]") != 2 {
		t.Errorf("standard output %q, summary %q", stdout.String(), s)
	}
}

// TestDryRefused: a dry run whose base URL is not on loopback, or that has
// none, is refused before any process starts and before the calls are
// stated; so is a model that is not one id, and a key with whitespace around
// it or a control character in it.
func TestDryRefused(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, vars := range []map[string]string{
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k", "LIVE_MODEL": "m"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k", "LIVE_MODEL": "m", "LIVE_BASE_URL": "https://api.openai.com/v1"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k", "LIVE_MODEL": "m", "LIVE_BASE_URL": "http://localhost:4010"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k", "LIVE_MODEL": "a model", "LIVE_BASE_URL": "http://127.0.0.1:4010"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k ", "LIVE_MODEL": "m", "LIVE_BASE_URL": "http://127.0.0.1:4010"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": " k", "LIVE_MODEL": "m", "LIVE_BASE_URL": "http://127.0.0.1:4010"},
		{"LIVE_PRESET": "openai", "LIVE_KEY": "k\x00k", "LIVE_MODEL": "m", "LIVE_BASE_URL": "http://127.0.0.1:4010"},
	} {
		var stdout bytes.Buffer
		if code := run(context.Background(), []string{"preset", "-dry", "-stargaite", missing, "-contract", missing}, env(vars), &stdout); code != 2 ||
			!strings.HasPrefix(stdout.String(), "refused: ") || strings.Contains(stdout.String(), " calls, ") {
			t.Errorf("%v: exit %d: %s", vars, code, stdout.String())
		}
	}
}

// counted is standard output that notes how many calls the mock had
// received when the line stating the calls was written.
type counted struct {
	bytes.Buffer
	mock   *mockprovider.Server
	before int // -1 until the statement is written
}

func (c *counted) Write(p []byte) (int, error) {
	if c.before < 0 && bytes.Contains(p, []byte(" calls, each capped at 16 output tokens")) {
		c.before = len(c.mock.Calls())
	}
	return c.Buffer.Write(p)
}

// TestDryRun runs the flow of one preset against the mock provider, for a
// preset of each protocol, with the base URL the mock's on loopback: the
// calls stated before the first equal the calls the mock received, three,
// each with the key in its header and capped at 16 output tokens; the key is
// printed nowhere; the result is passed. A key the provider refuses, or a
// rate limit, fails the verify, and TestUsage does not run: one call. A
// refusal of TestUsage's first call fails it: two calls. Of each failure the
// status and the error's code are printed, and of the provider's text only
// the type, code and param of an error in JSON, never its message, which
// names the account and shows the key, in clear and partly masked. A provider that never answers fails at -timeout: the call is
// cancelled and nothing else is sent. serve and the CLI get an environment of
// their own: an admin key in the test's, too short for serve, would fail the
// run.
func TestDryRun(t *testing.T) {
	t.Setenv("STARGAITE_ADMIN_KEY", "short")
	bin := t.TempDir()
	stargaite, contract := filepath.Join(bin, "stargaite"), filepath.Join(bin, "contract.test")
	for _, args := range [][]string{
		{"build", "-o", stargaite, "./cmd/stargaite"},
		{"test", "-c", "-o", contract, "./tests/contract"},
	} {
		cmd := exec.Command("go", args...)
		cmd.Dir = filepath.Join("..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	const key, account, masked = "dry-run-key-0123456789", "org-SECRET123", "dry-r*****6789"
	message := func(status int, code string) mockprovider.Step {
		return mockprovider.Step{Status: status, Body: []byte(`{"error":{"message":"Incorrect API key provided: ` + key + `, also known as ` + masked +
			`, in organization ` + account + `","type":"invalid_request_error","code":"` + code + `"}}`)}
	}
	// wrapped is an error whose message is the upstream's own error in JSON,
	// as a proxy may answer: the gateway keeps only the message.
	wrapped := func(status int, upstream string) mockprovider.Step {
		quoted, _ := json.Marshal(upstream)
		return mockprovider.Step{Status: status, Body: []byte(`{"error":{"message":` + string(quoted) + `}}`)}
	}
	secrets := "Incorrect API key provided: " + key + ", also known as " + masked + ", in organization " + account
	openaiError := `{"error":{"message":"` + secrets + `","type":"invalid_request_error","code":"some_code","param":"max_completion_tokens"}}`
	anthropicError := `{"type":"error","error":{"type":"not_found_error","message":"` + secrets + `"}}`
	answered := mockprovider.Step{Status: 200, Body: []byte(`{"id":"chatcmpl-mock","object":"chat.completion","created":0,"model":"mock",` +
		`"choices":[{"index":0,"message":{"role":"assistant","content":"391"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)}
	verifyFailed := "| openai | mock-model | failed | not run | failed: targets verify |"
	for _, c := range []struct {
		name, preset, header, value, cap string
		steps                            []mockprovider.Step
		want, shows                      string
		calls, code                      int
	}{
		{"openai", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`, nil,
			"| openai | mock-model | passed | passed | passed |", "--- PASS: TestUsage", 3, 0},
		{"anthropic", "anthropic", "X-Api-Key", key, `"max_tokens":16`, nil,
			"| anthropic | mock-model | passed | passed | passed |", "--- PASS: TestUsage", 3, 0},
		{"refused", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{message(401, "invalid_api_key")}, verifyFailed, "status      401\nreasoning   -\noutput      0\nerror       upstream_auth_error\ncause       type=invalid_request_error code=invalid_api_key\nprovider    (message not printed: the log is public)\nbody ", 1, 1},
		{"rate limited", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{message(429, "rate_limit_exceeded")}, verifyFailed, "status      429\nreasoning   -\noutput      0\nerror       upstream_error\ncause       type=invalid_request_error code=rate_limit_exceeded\nprovider    (message not printed: the log is public)\nbody ", 1, 1},
		{"usage refused", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{answered, message(400, "invalid_value")}, "| openai | mock-model | passed | failed | failed: TestUsage |",
			`synchronous answer without usage: 400 [answer not printed: error type "invalid_request_error", code "upstream_error", param "?"]`, 2, 1},
		{"bad request", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{wrapped(400, openaiError)}, verifyFailed,
			"status      400\nreasoning   -\noutput      0\nerror       upstream_error type=invalid_request_error code=some_code param=max_completion_tokens\nbody ", 1, 1},
		{"not found", "anthropic", "X-Api-Key", key, `"max_tokens":16`,
			[]mockprovider.Step{wrapped(404, anthropicError)}, "| anthropic | mock-model | failed | not run | failed: targets verify |",
			"error       upstream_error\nprovider    type=not_found_error code=? param=?\nbody ", 1, 1},
		{"not found, a sentence", "anthropic", "X-Api-Key", key, `"max_tokens":16`,
			[]mockprovider.Step{{Status: 404, Body: []byte(anthropicError)}}, "| anthropic | mock-model | failed | not run | failed: targets verify |",
			"error       upstream_error\ncause       type=not_found_error\nprovider    (message not printed: the log is public)\nbody ", 1, 1},
		{"openai 400", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{{Status: 400, Body: []byte(openaiError)}}, verifyFailed,
			"status      400\nreasoning   -\noutput      0\nerror       upstream_error\ncause       type=invalid_request_error code=some_code param=max_completion_tokens\nbody ", 1, 1},
		{"timeout", "openai", "Authorization", "Bearer " + key, `"max_completion_tokens":16`,
			[]mockprovider.Step{{Delay: time.Minute}}, verifyFailed, "--max-output-tokens 16: signal: killed\n", 1, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			mock := mockprovider.New()
			mock.Script(c.steps...)
			srv := httptest.NewServer(mock)
			t.Cleanup(srv.Close)
			summary := filepath.Join(t.TempDir(), "summary")
			stdout := &counted{mock: mock, before: -1}
			timeout := "1m"
			if c.name == "timeout" {
				timeout = "3s"
			}
			began := time.Now()
			code := run(t.Context(), []string{"preset", "-dry", "-timeout", timeout, "-stargaite", stargaite, "-contract", contract}, env(map[string]string{
				"LIVE_PRESET": c.preset, "LIVE_KEY": key, "LIVE_MODEL": "mock-model", "LIVE_BASE_URL": srv.URL, "GITHUB_STEP_SUMMARY": summary,
			}), stdout)
			took, calls, s := time.Since(began), mock.Calls(), read(t, summary)
			if code != c.code || !strings.Contains(s, c.want) || c.name == "timeout" && took > 20*time.Second {
				t.Fatalf("exit %d after %v, summary %q, output:\n%s", code, took, s, stdout.String())
			}
			if stdout.before != 0 || len(calls) != c.calls || !strings.HasPrefix(s, c.preset+": 3 calls, ") {
				t.Errorf("%d calls received before the statement, %d in all, want 0 and %d; summary %q", stdout.before, len(calls), c.calls, s)
			}
			for _, call := range calls {
				if call.Header.Get(c.header) != c.value || !bytes.Contains(call.Body, []byte(c.cap)) {
					t.Errorf("%s %s: %s %q, body %s", call.Method, call.Path, c.header, call.Header.Get(c.header), call.Body)
				}
			}
			// serve is gone when run returns, but the mock's handler learns of
			// the closed connection on its own time: wait for it, 5 s at most.
			for deadline := time.Now().Add(5 * time.Second); c.name == "timeout" && len(calls) == 1 && calls[0].Ended.IsZero() && time.Now().Before(deadline); calls = mock.Calls() {
				time.Sleep(20 * time.Millisecond)
			}
			if c.name == "timeout" && (len(calls) != 1 || !calls[0].Cancelled) {
				t.Errorf("the hanging call was not cancelled: %+v", calls)
			}
			for _, secret := range []string{key, account, masked} {
				if strings.Contains(stdout.String(), secret) || strings.Contains(s, secret) {
					t.Errorf("%q printed:\n%s", secret, stdout.String())
				}
			}
			if !strings.Contains(stdout.String(), c.shows) {
				t.Errorf("the output does not show %q:\n%s", c.shows, stdout.String())
			}
		})
	}
}

// TestFields: of the provider's text only an error's type, code and param
// are printed, each an enum or a name, else "?": from JSON cut short, a
// numeric code, a quoted line; a text with none of them is not printed; a
// cause line keeps its three fields, each re-checked.
func TestFields(t *testing.T) {
	for _, c := range []struct{ answer, want string }{
		{`provider    {"error":{"message":"org-SECRET123","type":"invalid_request_error","code":1113,"param":"max_tok`,
			"provider    type=invalid_request_error code=1113 param=?\n"},
		{`provider    {"type":"error","error":{"type":"org-SECRET123 is over its limit","code":null}}`, "provider    type=? code=? param=?\n"},
		{`provider    "{\"error\":{\"code\":\"some_code\",\"message\":\"a\\nb org-SECRET123\"}}\n"`, "provider    type=? code=some_code param=?\n"},
		{`provider    Incorrect key org-SECRET123, "type": "x"`, "provider    (message not printed: the log is public)\n"},
		{`error       upstream_error: the provider answered 404`, "error       upstream_error\n"},
		{`cause       type=invalid_request_error code=org-SECRET123,x param=p extra=org-SECRET123`, "cause       type=invalid_request_error code=? param=p\n"},
		{`cause       type=invalid_request_error param=messages[0].role`, "cause       type=invalid_request_error param=messages[0].role\n"},
	} {
		if got := verified([]byte(c.answer + "\n")); got != c.want {
			t.Errorf("%s: got %q, want %q", c.answer, got, c.want)
		}
	}
}
