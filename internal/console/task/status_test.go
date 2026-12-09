package task

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jorlaru/stargaite/internal/admintest"
	"github.com/jorlaru/stargaite/internal/cli"
	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/ui"
	"github.com/jorlaru/stargaite/internal/console/ui/plain"
)

// cliRunner runs the CLI in process against env, as the container would.
func cliRunner(env map[string]string) proxy.Runner {
	return func(_ context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		if stdin == nil {
			stdin = strings.NewReader("")
		}
		return cli.Main(args, func(k string) string { return env[k] }, stdin, stdout, stderr), nil
	}
}

// reply is a canned answer: what the CLI prints and its exit code.
type reply struct {
	out  string
	code int
}

// cannedRunner answers by the joined arguments and records each call; a call
// it has no answer for fails the test.
func cannedRunner(t *testing.T, answers map[string]reply, calls *[]string) proxy.Runner {
	return func(_ context.Context, args []string, _ io.Reader, stdout, _ io.Writer) (int, error) {
		key := strings.Join(args, " ")
		*calls = append(*calls, key)
		r, ok := answers[key]
		if !ok {
			t.Errorf("unexpected call %q", key)
			return 2, nil
		}
		_, _ = io.WriteString(stdout, r.out)
		return r.code, nil
	}
}

func hasLines(t *testing.T, out string, want ...string) {
	t.Helper()
	lines := strings.Split(out, "\n")
	for _, w := range want {
		found := false
		for _, l := range lines {
			found = found || l == w
		}
		if !found {
			t.Errorf("no line %q in:\n%s", w, out)
		}
	}
}

// serial runs next one call at a time, for a canned runner, which is not
// safe for the home's concurrent reads.
func serial(next proxy.Runner) proxy.Runner {
	var mu sync.Mutex
	return func(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return next(ctx, args, stdin, stdout, stderr)
	}
}

// psClone is a host whose docker runs sh for compose ps -q and answers
// compose ps -a -q with a container, with no git on PATH, so the clone's
// version is dev.
func psClone(t *testing.T, sh string) *host.Host {
	t.Helper()
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "docker"), "#!/bin/sh\ncase \"$*\" in\n'compose ps -q') "+sh+" ;;\n'compose ps -a -q') echo c0ffee ;;\n*) exit 9 ;;\nesac\n", 0o755)
	t.Setenv("PATH", bin)
	return host.New(t.TempDir())
}

// gitClone is a clone of a bare upstream, its branch main tracking
// origin/main, with ahead commits pushed to the upstream after it, so a
// fetch finds them. It returns the clone and the real git's directory.
func gitClone(t *testing.T, ahead int) (clone, gitDir string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git in this image")
	}
	root := t.TempDir()
	up, other := filepath.Join(root, "up.git"), filepath.Join(root, "other")
	clone = filepath.Join(root, "clone")
	git := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(real, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(n int) {
		f := "f" + strconv.Itoa(n)
		if err := os.WriteFile(filepath.Join(other, f), []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		git(other, "add", f)
		git(other, "commit", "-q", "-m", f)
	}
	git(root, "init", "-q", "--bare", "-b", "main", up)
	git(root, "init", "-q", "-b", "main", other)
	commit(0)
	git(other, "remote", "add", "origin", up)
	git(other, "push", "-q", "-u", "origin", "main")
	git(root, "clone", "-q", up, clone)
	for i := 1; i <= ahead; i++ {
		commit(i)
	}
	if ahead > 0 {
		git(other, "push", "-q", "origin", "main")
	}
	return clone, filepath.Dir(real)
}

// statusWorld is the world on admintest.Plane: ready, read through the real
// CLI, with nothing in it.
func statusWorld(t *testing.T) (*world, string) {
	t.Helper()
	env, port := admintest.Plane(t)
	w := worldOn(t, env)
	writeFile(t, filepath.Join(w.h.Dir, ".env"), "STARGAITE_PORT="+port+"\n", 0o600)
	return w, port
}

// status runs Status with the plain front and answers.
func status(h *host.Host, runner proxy.Runner, answers map[string]string) (string, error) {
	return statusIn(false, h, runner, answers)
}

// statusIn is status, in colour as at a terminal when colour is true.
func statusIn(colour bool, h *host.Host, runner proxy.Runner, answers map[string]string) (string, error) {
	var out bytes.Buffer
	res, err := Status(context.Background(), ui.New(plain.New(&out).WithColour(colour), answers), proxy.New(runner), h)
	if res != "" {
		return "result " + res, errors.New("a result")
	}
	return out.String(), err
}

func TestStatusExample(t *testing.T) {
	w, port := statusWorld(t)
	w.must("apply", "-f", "../../../config.example.yaml")
	w.must("targets", "add", "openrouter/x/y", "--kind", "chat")
	w.h.Console = "c1"
	out, err := status(w.h, serial(w.runner), nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	lines := strings.Split(out, "\n")
	if want := "StargAIte " + cli.Version + " · running · http://127.0.0.1:" + port + "/v1 · console c1"; lines[0] != want || lines[1] != "" {
		t.Errorf("first lines %q, want %q", lines[:2], want)
	}
	hasLines(t, out,
		"  Providers  anthropic, minimax-plan, openrouter, tei-embed, tei-rerank",
		"  Aliases    deep → anthropic/claude-sonnet-5-5",
		"             fast → minimax-plan/MiniMax-M3.1-Flash, then openrouter/qwen/qwen-3.6-flash",
		"  Keys       classifier-flow (fast, embed, rerank)",
		"             invoice-agent (fast, deep) · 60 rpm",
		"  Budgets    instance 2000 USD, resets monthly",
		"             alias deep 500 USD, resets monthly",
		"             key invoice-agent 100 USD, resets monthly",
		"  Traces     https://langfuse.example.com/api/public/otel",
		"Needs attention",
		"  ! target openrouter/x/y is in no alias",
		"      ./setup.sh cli targets remove openrouter/x/y --yes",
		"Next",
		"  ./setup.sh alias --alias deep    a fallback for alias deep, which has one model",
		"  ./setup.sh alias --alias rerank  a fallback for alias rerank, which has one model",
		"  ./setup.sh cli --help            everything else",
	)
}

// TestStatusNotSetUp: as the default view, nothing set up is ErrNotSetUp
// with nothing said; asked for, the status says it.
func TestStatusNotSetUp(t *testing.T) {
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "docker"), "#!/bin/sh\ncase \"$*\" in\n'compose ps -q'|'compose ps -a -q') ;;\n*) exit 9 ;;\nesac\n", 0o755)
	t.Setenv("PATH", bin)
	h := host.New(t.TempDir())
	var calls []string
	out, err := status(h, cannedRunner(t, nil, &calls), map[string]string{"default": "yes"})
	if !errors.Is(err, ErrNotSetUp) || out != "" || len(calls) != 0 {
		t.Fatalf("default: %v, calls %q\n%s", err, calls, out)
	}
	out, err = status(h, cannedRunner(t, nil, &calls), nil)
	if err != nil || out != "StargAIte · not installed · http://127.0.0.1:4000/v1 · console dev\n\nNext\n  ./setup.sh install  the first run\n" {
		t.Fatalf("asked: %v\n%q", err, out)
	}

	// A container, a provider and an alias, but no key.
	w, _ := statusWorld(t)
	w.must("providers", "add", "mock", "--protocol", "openai", "--base-url", "http://127.0.0.1:9/v1", "--allow-private-network", "--billing", "none")
	w.target("mock/m", "--kind", "chat")
	w.must("models", "add", "a", "--target", "mock/m")
	if out, err = status(w.h, serial(w.runner), map[string]string{"default": "yes"}); !errors.Is(err, ErrNotSetUp) || out != "" {
		t.Fatalf("no key: %v\n%s", err, out)
	}
	w.must("keys", "create", "--model", "a", "--", "k")
	if out, err = status(w.h, serial(w.runner), map[string]string{"default": "yes"}); err != nil || !strings.Contains(out, "  Keys       k (a)\n") {
		t.Fatalf("set up: %v\n%s", err, out)
	}
}

// TestStatusStoppedNotReady: a stopped container, or one not ready, is said
// with the commands that help, and no CLI call.
func TestStatusStoppedNotReady(t *testing.T) {
	var calls []string
	out, err := status(psClone(t, "printf ''"), cannedRunner(t, nil, &calls), nil)
	if err != nil || len(calls) != 0 || out != "StargAIte · stopped · http://127.0.0.1:4000/v1 · console dev\n\nNext\n"+
		"  ./setup.sh start  start it\n  ./setup.sh logs   its last log lines\n" {
		t.Fatalf("stopped: %v, calls %q\n%q", err, calls, out)
	}
	// At a terminal the head is coloured by the state: stopped yellow.
	if out, _ := statusIn(true, psClone(t, "printf ''"), cannedRunner(t, nil, &calls), nil); !strings.HasPrefix(out, "\x1b[33mStargAIte · stopped · ") ||
		strings.Count(out, "\x1b[") != 2 {
		t.Errorf("stopped in colour: %q", out)
	}
	h := psClone(t, "echo c0ffee")
	p := closedPort(t)
	writeFile(t, filepath.Join(h.Dir, ".env"), "STARGAITE_PORT="+p+"\n", 0o600)
	h.ShortenWaits(0)
	out, err = status(h, cannedRunner(t, nil, &calls), map[string]string{"default": "yes"})
	if err != nil || len(calls) != 0 || !strings.HasPrefix(out, "StargAIte · not ready · http://127.0.0.1:"+p+"/v1 · console dev\n") ||
		!strings.Contains(out, "  ./setup.sh restart  restart it\n") {
		t.Fatalf("not ready: %v, calls %q\n%s", err, calls, out)
	}
	if out, _ := statusIn(true, h, cannedRunner(t, nil, &calls), map[string]string{"default": "yes"}); !strings.HasPrefix(out, "\x1b[31mStargAIte · not ready · ") {
		t.Errorf("not ready in colour: %q", out)
	}
}

// TestStatusAttention: each finding in words with its command, a check
// saying its paid calls; a provider no alias reaches with the commands that
// remove it, and a target in no alias.
func TestStatusAttention(t *testing.T) {
	w, _ := statusWorld(t)
	var calls []string
	w.runner = serial(cannedRunner(t, map[string]reply{
		"version --json": {out: `{"version":"v1"}`},
		"export --json": {out: `{"version":1,"providers":{"p":{"api_key_env":"P_KEY"},"q":{"api_key_env":"Q_KEY"},"r":{},"s":{"api_key_env":"P_KEY"}},` +
			`"targets":{"p/m":{"kind":"chat","reasoning":{"levels":["low","high"],"can_disable":true}},"p/n":{"kind":"chat"},"q/m":{"kind":"chat"}},` +
			`"models":{"a":{"targets":["p/m"]}},"keys":{"k":{"models":["*"]}}}`},
		"validate --json": {out: `{"findings":[{"severity":"warning","code":"target_unverified","resource":"targets/p/m","message":"never verified"},` +
			`{"severity":"warning","code":"credential_unresolved","resource":"providers/p","message":"P_KEY is not set"}]}`},
	}, &calls))
	out, err := status(w.h, w.runner, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := "\nNeeds attention\n" +
		"  ! target p/m is not checked yet (3 paid call(s))\n" +
		"      ./setup.sh cli targets verify p/m --max-output-tokens 64\n" +
		"  ! provider p: its key is not in the container yet\n" +
		"      ./setup.sh provider --provider p --replace\n" +
		"  ! provider q is in no alias: ./setup.sh alias makes one toward it, or this removes it\n" +
		"      ./setup.sh cli targets remove q/m --yes\n" +
		"      ./setup.sh cli providers remove q --yes\n" +
		"      ./setup.sh secret Q_KEY --unset\n" +
		"  ! provider r is in no alias: ./setup.sh alias makes one toward it, or this removes it\n" +
		"      ./setup.sh cli providers remove r --yes\n" +
		"  ! provider s is in no alias: ./setup.sh alias makes one toward it, or this removes it\n" +
		"      ./setup.sh cli providers remove s --yes\n" + // P_KEY is p's too: kept
		"  ! target p/n is in no alias\n" +
		"      ./setup.sh cli targets remove p/n --yes\n\nNext\n"
	if !strings.Contains(out, want) || !strings.Contains(out, "  Keys       k (every alias)\n") ||
		!strings.Contains(out, "./setup.sh cli settings set --budget limit_usd=<usd>,reset_interval=monthly  a cap on what the instance spends\n") {
		t.Errorf("out:\n%s\nwant within:\n%s", out, want)
	}
	if len(calls) != 3 {
		t.Errorf("CLI calls %q", calls)
	}
	// At a terminal: running green, each "!" row yellow, the commands as they are.
	out, _ = statusIn(true, w.h, w.runner, nil)
	if !strings.HasPrefix(out, "\x1b[32mStargAIte v1 · running · ") ||
		!strings.Contains(out, "\n\x1b[33m  ! target p/m is not checked yet (3 paid call(s))\x1b[m\n      ./setup.sh cli targets verify p/m --max-output-tokens 64\n") {
		t.Errorf("in colour:\n%q", out)
	}
}

// TestStatusReadFails: a read that fails says the first line and a rebuild,
// then returns its error.
func TestStatusReadFails(t *testing.T) {
	w, _ := statusWorld(t)
	var calls []string
	w.runner = serial(cannedRunner(t, map[string]reply{
		"version --json": {out: `{"version":"v1"}`}, "export --json": {out: `{"error":{"message":"broken"}}`, code: 1},
		"validate --json": {out: `{"findings":[]}`},
	}, &calls))
	out, err := status(w.h, w.runner, nil)
	if err == nil || !strings.Contains(err.Error(), "broken") || !strings.HasPrefix(out, "StargAIte v1 · running") || strings.Contains(out, "Next") {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestStatusCheck: with check, the clone's upstream is fetched and the
// upgrade line said first; a fetch refused stops before any CLI call.
func TestStatusCheck(t *testing.T) {
	for _, tc := range []struct {
		ahead    int
		detached bool
		first    string
	}{
		{1, false, "upgrade: 1 new commit(s) on origin/main; ./setup.sh upgrade applies them"},
		{0, false, "upgrade: none, up to date with origin/main"},
		{0, true, ""},
	} {
		dir, gitDir := gitClone(t, tc.ahead)
		if tc.detached {
			cmd := exec.Command(filepath.Join(gitDir, "git"), "checkout", "-q", "--detach", "HEAD")
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		}
		bin := t.TempDir()
		writeFile(t, filepath.Join(bin, "docker"), "#!/bin/sh\ncase \"$*\" in\n'compose ps -q'|'compose ps -a -q') ;;\n*) exit 9 ;;\nesac\n", 0o755)
		t.Setenv("PATH", bin+":"+gitDir)
		var calls []string
		out, err := status(host.New(dir), cannedRunner(t, nil, &calls), map[string]string{"check": "yes"})
		if tc.detached {
			if err == nil || !strings.Contains(err.Error(), "HEAD is detached") || out != "" || len(calls) != 0 {
				t.Fatalf("detached: err %v, out %q, calls %q", err, out, calls)
			}
			continue
		}
		if lines := strings.Split(out, "\n"); err != nil || lines[0] != tc.first || !strings.HasPrefix(lines[1], "StargAIte · not installed") {
			t.Fatalf("ahead %d: err %v, out:\n%s", tc.ahead, err, out)
		}
	}
}

// TestStatusCheckRelease: at a release, --check says how to move to a newer
// release instead of fetching, which its detached HEAD would refuse.
func TestStatusCheckRelease(t *testing.T) {
	dir, gitDir := gitClone(t, 1)
	cmd := exec.Command(filepath.Join(gitDir, "git"), "checkout", "-q", "--detach", "HEAD")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	bin := t.TempDir()
	writeFile(t, filepath.Join(bin, "docker"), "#!/bin/sh\ncase \"$*\" in\n'compose ps -q'|'compose ps -a -q') ;;\n*) exit 9 ;;\nesac\n", 0o755)
	t.Setenv("PATH", bin+":"+gitDir)
	h := host.New(dir)
	h.Release, h.Console = testRelease, "v0.1.0"
	var calls []string
	out, err := status(h, cannedRunner(t, nil, &calls), map[string]string{"check": "yes"})
	if lines := strings.Split(out, "\n"); err != nil || lines[0] != "upgrade: this clone is at release v0.1.0; "+newerRelease ||
		!strings.HasPrefix(lines[1], "StargAIte · not installed") {
		t.Fatalf("err %v, out:\n%s", err, out)
	}
}

func TestMenuFresh(t *testing.T) {
	var subs []string
	for _, e := range Menu() {
		subs = append(subs, e.Sub)
		if e.Run == nil {
			t.Errorf("%s: no Run", e.Sub)
		}
	}
	if want := []string{"install", "provider", "alias", "key", "status", "secret", "remote", "upgrade", "logs", "uninstall", "backup", "restore",
		"stop", "start", "restart"}; !slices.Equal(subs, want) {
		t.Fatalf("subcommands %q, want %q", subs, want)
	}
	m := Menu()
	m[0].Flags[0] = "x"
	if Menu()[0].Flags[0] != "port" {
		t.Fatal("a change to one Menu reached the next")
	}
}
