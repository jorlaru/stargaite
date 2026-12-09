package host

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakes writes each script into a new directory and makes that directory the
// whole PATH. A script calls other tools by absolute path.
func fakes(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	return dir
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(b)
}

func TestFindNeedsComposeYAML(t *testing.T) {
	clone := t.TempDir()
	exe := filepath.Join(clone, "bin", "stargaite-console")
	write(t, exe, "")
	_, err := Find(exe, os.Getuid())
	want := "compose.yaml is not in " + clone + ", the parent of bin/: run ./setup.sh from the clone of stargaite"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
}

func TestFindFollowsSymlink(t *testing.T) {
	clone := t.TempDir()
	exe := filepath.Join(clone, "bin", "stargaite-console")
	write(t, exe, "")
	write(t, filepath.Join(clone, "compose.yaml"), "services: {}\n")
	t.Chdir(t.TempDir()) // Find changes to the clone; this puts the directory back
	link := filepath.Join(t.TempDir(), "console")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	h, err := Find(link, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(clone)
	if h.Dir != want || h.bound != localBound {
		t.Fatalf("Dir = %q, bound %v; want %q", h.Dir, h.bound, want)
	}
}

func TestCLIArgv(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `printf '%s\n' "$*" >> ` + log + "\necho '{}'\n"})
	h := New(t.TempDir())
	var out strings.Builder
	code, err := h.CLI(context.Background(), []string{"providers", "list", "--json"}, nil, &out, nil)
	if err != nil || code != 0 || out.String() != "{}\n" {
		t.Fatalf("code %d, err %v, out %q", code, err, out.String())
	}
	write(t, filepath.Join(h.Dir, "compose.override.yaml"), "services: {}\n") // an override without TLS
	if _, err := h.CLI(context.Background(), []string{"providers", "list", "--json"}, nil, &out, nil); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(h.Dir, "compose.override.yaml"), "# setup: tls_name=localhost\n# setup: tls_ca=cert.pem\nservices: {}\n")
	if _, err := h.CLI(context.Background(), []string{"providers", "list", "--json"}, nil, &out, nil); err != nil {
		t.Fatal(err)
	}
	want := "compose exec -T stargaite /stargaite providers list --json\n" +
		"compose exec -T stargaite /stargaite providers list --json\n" +
		"compose exec -T -e STARGAITE_ADMIN_URL=https://localhost:4001 -e SSL_CERT_FILE=/tls/cert.pem stargaite /stargaite providers list --json\n"
	if got := read(t, log); got != want {
		t.Fatalf("argv:\n%s\nwant:\n%s", got, want)
	}
}

// TestCLIStdinPipe: CLI hands its standard input, the reader of an os.Pipe,
// to the command itself. A command that exits without reading it returns at
// once though the writer stays open, and one that reads it ends when the
// writer closes.
func TestCLIStdinPipe(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "log")
	fakes(t, map[string]string{"docker": `[ "$FAKE" = read ] || exit 0
/bin/cat >/dev/null; echo eof >>` + log + "\n"})
	h := New(t.TempDir())
	pipe := func() (*os.File, *os.File) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		return r, w
	}

	r, _ := pipe()
	start := time.Now()
	code, err := h.CLI(context.Background(), []string{"version"}, r, &strings.Builder{}, nil)
	if code != 0 || err != nil || time.Since(start) > 2*time.Second {
		t.Fatalf("a command that does not read: code %d, err %v, after %v", code, err, time.Since(start))
	}

	t.Setenv("FAKE", "read")
	r, w := pipe()
	type result struct {
		code int
		err  error
	}
	done := make(chan result, 1)
	go func() {
		code, err := h.CLI(context.Background(), []string{"version"}, r, &strings.Builder{}, nil)
		done <- result{code, err}
	}()
	select {
	case got := <-done:
		t.Fatalf("returned before the writer closed: %+v", got)
	case <-time.After(300 * time.Millisecond):
	}
	_ = w.Close()
	select {
	case got := <-done:
		if got.code != 0 || got.err != nil || read(t, log) != "eof\n" {
			t.Fatalf("after the close: %+v, log %q", got, read(t, log))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CLI did not return within 2 s of the writer's close")
	}
}

func TestCLIRefusesBadTLSName(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `printf '%s\n' "$*" >> ` + log + "\n"})
	for _, tc := range []struct{ override, want string }{
		{"# setup: tls_name=a b\n", "compose.override.yaml: tls_name is not a host name"},
		{"# setup: tls_name=localhost\n# setup: tls_ca=../ca.pem\n", "compose.override.yaml: tls_ca is not a file name in tls/"},
	} {
		h := New(t.TempDir())
		write(t, filepath.Join(h.Dir, "compose.override.yaml"), tc.override)
		_, err := h.CLI(context.Background(), []string{"version", "--json"}, nil, &strings.Builder{}, nil)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("err = %v, want %q", err, tc.want)
		}
	}
	if got := read(t, log); got != "" {
		t.Fatalf("docker ran: %q", got)
	}
}

func TestContainerRuns(t *testing.T) {
	fakes(t, map[string]string{"docker": `[ "$*" = "compose ps -q" ] || exit 9
case "$FAKE" in
runs) echo c0ffee ;;
none) ;;
fail) echo sk-hand-edited-secret >&2; echo sk-hand-edited-secret; exit 1 ;;
esac
`})
	h := New(t.TempDir())
	for _, tc := range []struct {
		fake string
		want bool
		err  string
	}{
		{"runs", true, ""},
		{"none", false, ""},
		{"fail", false, "docker compose ps failed with exit 1"},
	} {
		t.Setenv("FAKE", tc.fake)
		got, err := h.ContainerRuns(context.Background())
		if got != tc.want || (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
			t.Fatalf("%s: got %v, %v; want %v, %q", tc.fake, got, err, tc.want, tc.err)
		}
	}
}

func TestCloneVersion(t *testing.T) {
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git in this image")
	}
	repo := t.TempDir()
	write(t, filepath.Join(repo, "f"), "x\n")
	for _, args := range [][]string{
		{"init", "-q"}, {"add", "f"},
		{"-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "-m", "one"},
	} {
		cmd := exec.Command(gitPath, args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	cmd := exec.Command(gitPath, "rev-parse", "--short", "HEAD")
	cmd.Dir = repo
	short, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := New(repo).CloneVersion(context.Background()), strings.TrimSpace(string(short)); got != want {
		t.Fatalf("CloneVersion = %q, want %q", got, want)
	}
	t.Setenv("PATH", t.TempDir())
	if got := New(repo).CloneVersion(context.Background()); got != "dev" {
		t.Fatalf("CloneVersion without git = %q, want dev", got)
	}
}

// gone reports whether pid is no longer a live process: it does not exist,
// or it is a zombie that nobody reaps (a container whose init does not).
func gone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
	return len(fields) > 0 && fields[0] == "Z"
}

func TestCaptureCancelSignalsGroup(t *testing.T) {
	logs := t.TempDir()
	log, pids := filepath.Join(logs, "log"), filepath.Join(logs, "pids")
	fakes(t, map[string]string{"hang": "trap 'echo INT >> " + log + "; exit 130' INT\n" +
		"/bin/sleep 60 &\necho $! > " + pids + ".tmp\n/bin/mv " + pids + ".tmp " + pids + "\nwait\n"})
	h := New(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		err error
		at  time.Time
	}
	done := make(chan result, 1)
	go func() {
		_, _, err := h.Capture(ctx, "hang")
		done <- result{err, time.Now()}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for read(t, pids) == "" {
		if time.Now().After(deadline) {
			t.Fatal("the fake never started its grandchild")
		}
		time.Sleep(10 * time.Millisecond)
	}
	grandchild, err := strconv.Atoi(strings.TrimSpace(read(t, pids)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(grandchild, syscall.SIGKILL) })
	cancelled := time.Now()
	cancel()
	var r result
	select {
	case r = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Capture did not return within 30 s of the cancel")
	}
	if took := r.at.Sub(cancelled); took < 9*time.Second || took > 15*time.Second {
		t.Fatalf("Capture returned %v after the cancel, want 9 s to 15 s (killDelay)", took)
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", r.err)
	}
	if got := read(t, log); got != "INT\n" {
		t.Fatalf("log = %q, want INT", got)
	}
	// SIGKILL is delivered asynchronously: the grandchild may still be on
	// its way out for a moment after Capture returns.
	for deadline := time.Now().Add(2 * time.Second); !gone(grandchild); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("grandchild %d survived the cancel", grandchild)
		}
	}
}

func TestLocalBoundCuts(t *testing.T) {
	if New("x").bound != 20*time.Second || localBound != 20*time.Second {
		t.Fatalf("bound = %v, want 20s", New("x").bound)
	}
	fakes(t, map[string]string{"docker": "exec /bin/sleep 60\n", "git": "exec /bin/sleep 60\n"})
	h := New(t.TempDir())
	h.bound = 100 * time.Millisecond
	start := time.Now()
	_, err := h.ContainerRuns(context.Background())
	if err == nil || err.Error() != "docker compose ps did not answer within 100ms" || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v", err, time.Since(start))
	}
	start = time.Now()
	if got := h.CloneVersion(context.Background()); got != "dev" || time.Since(start) > 2*time.Second {
		t.Fatalf("CloneVersion = %q after %v", got, time.Since(start))
	}
}

func TestCaptureLimit(t *testing.T) {
	fakes(t, map[string]string{"big": "/usr/bin/head -c 9437184 /dev/zero\n"})
	_, _, err := New(t.TempDir()).Capture(context.Background(), "big")
	if err == nil || err.Error() != "big wrote more than 8 MiB" {
		t.Fatalf("err = %v", err)
	}
}

func TestCaptureExitCode(t *testing.T) {
	fakes(t, map[string]string{"seven": "echo out; echo err >&2; exit 7\n"})
	out, code, err := New(t.TempDir()).Capture(context.Background(), "seven")
	if err != nil || code != 7 || string(out) != "out\n" {
		t.Fatalf("out %q, code %d, err %v", out, code, err)
	}
}

const rootText = "run as root in a clone that belongs to another user, the console would leave root-owned files " +
	"(.env, tls/, backups/, git objects) that break its next run and that user's git: run it as the clone's owner"

func TestRootRule(t *testing.T) {
	for _, tc := range []struct {
		uid, owner int
		refused    bool
	}{{0, 1000, true}, {0, 0, false}, {1000, 1000, false}, {1000, 0, false}} {
		err := rootRule(tc.uid, tc.owner)
		if tc.refused != (err != nil) || (err != nil && err.Error() != rootText) {
			t.Fatalf("rootRule(%d, %d) = %v", tc.uid, tc.owner, err)
		}
	}
	if err := New(t.TempDir()).RootRule(0); err == nil || err.Error() != rootText {
		t.Fatalf("root in the test's own temp dir: %v", err)
	}
	if err := New("/").RootRule(0); err != nil {
		t.Fatalf("root in a directory root owns: %v", err)
	}
	if err := New(t.TempDir()).RootRule(os.Getuid()); err != nil {
		t.Fatalf("the owner: %v", err)
	}
}

func TestFindRootRule(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "log")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\n"})
	clone := t.TempDir()
	exe := filepath.Join(clone, "bin", "stargaite-console")
	write(t, exe, "")
	write(t, filepath.Join(clone, "compose.yaml"), "services: {}\n")
	elsewhere := t.TempDir()
	t.Chdir(elsewhere)

	if _, err := Find(exe, 0); err == nil || err.Error() != rootText {
		t.Fatalf("Find as root: %v", err)
	}
	if wd, _ := os.Getwd(); wd != elsewhere || read(t, log) != "" {
		t.Fatalf("after the refusal: working directory %q, docker log %q", wd, read(t, log))
	}
	h, err := Find(exe, os.Getuid())
	if err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(clone)
	if wd, _ := os.Getwd(); h.Dir != want || wd != want {
		t.Fatalf("Dir %q, working directory %q; want %q", h.Dir, wd, want)
	}
}

// display runs Display and returns the lines said.
func display(t *testing.T, h *Host, name string, args ...string) ([]string, int, error) {
	t.Helper()
	var lines []string
	code, err := h.Display(context.Background(), func(l string) { lines = append(lines, l) }, name, args...)
	return lines, code, err
}

func TestDisplayLines(t *testing.T) {
	fakes(t, map[string]string{"two": "printf 'a\\nb\\n'; echo c >&2\n"})
	lines, code, err := display(t, New(t.TempDir()), "two")
	slices.Sort(lines) // standard error may interleave
	if code != 0 || err != nil || !slices.Equal(lines, []string{"a", "b", "c"}) {
		t.Fatalf("lines %q, code %d, err %v", lines, code, err)
	}
}

func TestDisplayCutsEnvLine(t *testing.T) {
	fakes(t, map[string]string{"docker": `echo 'failed to read /x/.env: line 3: unexpected character "'"'"'" in variable name "sk-hand-edited-secret"'
exit 1
`})
	lines, code, err := display(t, New(t.TempDir()), "docker", "compose", "up", "-d")
	if code != 1 || err != nil || !slices.Equal(lines, []string{"failed to read /x/.env: line 3"}) {
		t.Fatalf("lines %q, code %d, err %v", lines, code, err)
	}
	if strings.Contains(strings.Join(lines, "\n"), "sk-") {
		t.Fatalf("a line holds the secret: %q", lines)
	}
}

func TestDisplayLongLine(t *testing.T) {
	fakes(t, map[string]string{"long": "/usr/bin/head -c 70000 /dev/zero | /usr/bin/tr '\\0' x; echo; echo next\n"})
	lines, _, err := display(t, New(t.TempDir()), "long")
	if err != nil || len(lines) != 2 || lines[0] != strings.Repeat("x", lineLimit) || lines[1] != "next" {
		t.Fatalf("err %v, %d lines, the first %d bytes", err, len(lines), len(lines[0]))
	}
}

func TestChildOpensNoTTY(t *testing.T) {
	fakes(t, map[string]string{"tty": "(: </dev/tty) 2>/dev/null && echo tty || echo no-tty\n"})
	if lines, _, _ := display(t, New(t.TempDir()), "tty"); !slices.Equal(lines, []string{"no-tty"}) {
		t.Fatalf("lines %q", lines)
	}
}

// upHost is a Host whose readiness check counts its tries and answers ok.
func upHost(t *testing.T, ok bool) (*Host, *int) {
	t.Helper()
	h := New(t.TempDir())
	tries := 0
	h.readyCheck = func(context.Context) error {
		tries++
		if ok {
			return nil
		}
		return errors.New("not ready")
	}
	return h, &tries
}

func TestUp(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\necho Started\n"})
	h, tries := upHost(t, true)
	var said []string
	if err := h.Up(context.Background(), func(l string) { said = append(said, l) }, "--no-build"); err != nil {
		t.Fatal(err)
	}
	if read(t, log) != "compose up -d --no-build\n" || !slices.Equal(said, []string{"Started"}) || *tries != 1 {
		t.Fatalf("argv %q, said %q, tries %d", read(t, log), said, *tries)
	}
}

func TestUpBound(t *testing.T) {
	if New("x").upBound != 20*time.Minute {
		t.Fatalf("upBound = %v, want 20m", New("x").upBound)
	}
	fakes(t, map[string]string{"docker": "exec /bin/sleep 60\n"})
	h, tries := upHost(t, true)
	h.upBound = 100 * time.Millisecond
	start := time.Now()
	err := h.Up(context.Background(), func(string) {})
	if err == nil || err.Error() != "docker compose up was not done within 20 minutes; its output is above" ||
		time.Since(start) > 15*time.Second || *tries != 0 {
		t.Fatalf("err = %v after %v, %d readiness tries", err, time.Since(start), *tries)
	}
}

func TestUpFails(t *testing.T) {
	fakes(t, map[string]string{"docker": "exit 3\n"})
	h, tries := upHost(t, true)
	err := h.Up(context.Background(), func(string) {})
	if err == nil || err.Error() != "docker compose up failed or was interrupted; its output is above" || *tries != 0 {
		t.Fatalf("err = %v, %d readiness tries", err, *tries)
	}
	t.Setenv("PATH", t.TempDir()) // no docker: a start failure
	if err := h.Up(context.Background(), func(string) {}); err == nil ||
		err.Error() != "docker compose up failed or was interrupted; its output is above" || *tries != 0 {
		t.Fatalf("no docker: err = %v, %d readiness tries", err, *tries)
	}
}

func TestUpSIGINT(t *testing.T) {
	logs := t.TempDir()
	log, started := filepath.Join(logs, "log"), filepath.Join(logs, "started")
	fakes(t, map[string]string{"docker": "trap 'echo INT >> " + log + "; exit 130' INT\n" +
		"echo > " + started + "\n/bin/sleep 60\n"})
	h, tries := upHost(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- h.Up(ctx, func(string) {}) }()
	for deadline := time.Now().Add(10 * time.Second); read(t, started) == ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the fake never started")
		}
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || read(t, log) != "INT\n" || *tries != 0 {
			t.Fatalf("err = %v, log %q, %d readiness tries", err, read(t, log), *tries)
		}
	case <-time.After(12 * time.Second):
		t.Fatal("Up did not return within 12 s of the cancel")
	}
}

func TestWaitReadyNever(t *testing.T) {
	if r := New("x").ready; r.tries != 120 || r.pause != time.Second || r.try != 2*time.Second || r.bound != 120*time.Second {
		t.Fatalf("ready = %+v", r)
	}
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\necho 'a log line'\n"})
	for _, tls := range []bool{false, true} {
		_ = os.Remove(log)
		h, tries := upHost(t, false)
		h.ready.tries, h.ready.pause, h.ready.bound = 3, time.Millisecond, 2*time.Second
		if tls {
			write(t, filepath.Join(h.Dir, "compose.override.yaml"), "# setup: tls_name=localhost\nservices: {}\n")
		}
		var said []string
		err := h.WaitReady(context.Background(), func(l string) { said = append(said, l) })
		want := []string{"not ready within 120 s; the last 30 log lines:", "a log line"}
		if tls {
			want = append(want, "./setup.sh remote again repairs a remote that did not finish")
		}
		if err == nil || err.Error() != "the proxy did not become ready" || *tries != 3 || !slices.Equal(said, want) ||
			read(t, log) != "compose logs --tail 30 stargaite\n" {
			t.Fatalf("tls %v: err %v, tries %d, said %q, docker %q", tls, err, *tries, said, read(t, log))
		}
	}
}

func TestWaitReadyBound(t *testing.T) {
	fakes(t, map[string]string{"docker": "exit 0\n"})
	h, tries := upHost(t, false)
	h.ready.tries, h.ready.pause, h.ready.bound = 1000, time.Millisecond, 100*time.Millisecond
	start := time.Now()
	if err := h.WaitReady(context.Background(), func(string) {}); err == nil || time.Since(start) > 2*time.Second || *tries >= 1000 {
		t.Fatalf("err %v after %v, %d tries", err, time.Since(start), *tries)
	}
}

// TestWaitReadyEndedContext: a cancelled wait returns the context's error,
// says nothing and reads no log.
func TestWaitReadyEndedContext(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\n"})
	h, _ := upHost(t, false)
	h.ready.pause = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var said []string
	err := h.WaitReady(ctx, func(l string) { said = append(said, l) })
	if !errors.Is(err, context.Canceled) || len(said) != 0 || read(t, log) != "" {
		t.Fatalf("err %v, said %q, docker %q", err, said, read(t, log))
	}
}

// TestWaitReadyBadPlane: a data plane .env or the override cannot name is
// said at once, with no readiness try and no log read.
func TestWaitReadyBadPlane(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\n"})
	h, tries := upHost(t, false)
	h.ready.tries, h.ready.pause = 3, time.Millisecond
	write(t, filepath.Join(h.Dir, ".env"), "STARGAITE_PORT=0\n")
	var said []string
	err := h.WaitReady(context.Background(), func(l string) { said = append(said, l) })
	want := "STARGAITE_PORT in .env is not a port number, 1 to 65535: write it as STARGAITE_PORT=<n>"
	if err == nil || err.Error() != want || *tries != 0 || len(said) != 0 || read(t, log) != "" {
		t.Fatalf("err %v, tries %d, said %q, docker %q", err, *tries, said, read(t, log))
	}
}

// TestLogsBound: Logs says the container's last 30 lines, and a docker that
// hangs is cut at h.bound.
func TestLogsBound(t *testing.T) {
	logs := t.TempDir()
	log, pid := filepath.Join(logs, "argv"), filepath.Join(logs, "pid")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\necho 'a line'\necho 'another line'\n"})
	h := New(t.TempDir())
	var said []string
	h.Logs(context.Background(), func(l string) { said = append(said, l) })
	if !slices.Equal(said, []string{"a line", "another line"}) || read(t, log) != "compose logs --tail 30 stargaite\n" {
		t.Fatalf("said %q, docker %q", said, read(t, log))
	}

	fakes(t, map[string]string{"docker": "echo $$ > " + pid + "\nexec /bin/sleep 60\n"})
	h.bound = 100 * time.Millisecond
	start := time.Now()
	h.Logs(context.Background(), func(string) {})
	if time.Since(start) > 2*time.Second {
		t.Fatalf("Logs returned after %v", time.Since(start))
	}
	n, err := strconv.Atoi(strings.TrimSpace(read(t, pid)))
	if err != nil {
		t.Fatalf("the hanging docker never started: %v", err)
	}
	for deadline := time.Now().Add(2 * time.Second); !gone(n); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the hanging docker %d was not cut", n)
		}
	}
}

func TestContainerExists(t *testing.T) {
	fakes(t, map[string]string{"docker": `[ "$*" = "compose ps -a -q" ] || exit 9
case "$FAKE" in
exists) echo c0ffee ;;
none) ;;
fail) echo "STARGAITE_PORT=sk-hand-edited-secret" >&2; exit 1 ;;
esac
`})
	h := New(t.TempDir())
	for _, tc := range []struct {
		fake string
		want bool
		err  string
	}{
		{"exists", true, ""},
		{"none", false, ""},
		{"fail", false, "docker compose ps failed with exit 1"},
	} {
		t.Setenv("FAKE", tc.fake)
		got, err := h.ContainerExists(context.Background())
		if got != tc.want || (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
			t.Fatalf("%s: got %v, %v; want %v, %q", tc.fake, got, err, tc.want, tc.err)
		}
	}
}

// TestBuildVersion: Build runs up with --build and the clone's version in
// Compose's environment, then waits for readiness.
func TestBuildVersion(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$* STARGAITE_VERSION=$STARGAITE_VERSION" >> ` + log + "\n"})
	t.Setenv("STARGAITE_VERSION", "from-the-shell")
	h, tries := upHost(t, true)
	if err := h.Build(context.Background(), func(string) {}, "v-x"); err != nil {
		t.Fatal(err)
	}
	if got := read(t, log); got != "compose up -d --build STARGAITE_VERSION=v-x\n" || *tries != 1 {
		t.Fatalf("docker %q, %d readiness tries", got, *tries)
	}
}

// TestBuildQuiet: a build that works says none of Compose's lines; one that
// fails says its last 30, in order, before the error; one that runs out of
// time says what it wrote so far.
func TestBuildQuiet(t *testing.T) {
	for _, exit := range []int{0, 1} {
		fakes(t, map[string]string{"docker": "i=1; while [ $i -le 45 ]; do echo line $i; i=$((i+1)); done; echo err >&2; exit " + strconv.Itoa(exit) + "\n"})
		h, _ := upHost(t, true)
		var said []string
		err := h.Build(context.Background(), func(l string) { said = append(said, l) }, "v-x")
		var want []string
		if exit != 0 {
			want = append(want, "the build's last lines:")
			for i := 17; i <= 45; i++ {
				want = append(want, "line "+strconv.Itoa(i))
			}
			want = append(want, "err")
		}
		if (err != nil) != (exit != 0) || !slices.Equal(said, want) {
			t.Fatalf("exit %d: err %v, said %q", exit, err, said)
		}
	}
	fakes(t, map[string]string{"docker": "echo pulling\nexec /bin/sleep 60\n"})
	h, tries := upHost(t, true)
	h.upBound = 500 * time.Millisecond
	var said []string
	err := h.Build(context.Background(), func(l string) { said = append(said, l) }, "v-x")
	if err == nil || err.Error() != "docker compose up was not done within 20 minutes; its output is above" ||
		!slices.Equal(said, []string{"the build's last lines:", "pulling"}) || *tries != 0 {
		t.Fatalf("bound: err %v, said %q, %d readiness tries", err, said, *tries)
	}
}

// listen holds a loopback port open until the test ends, or reports false
// when it cannot be bound.
func listen(t *testing.T, port int) bool {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}
	t.Cleanup(func() { _ = l.Close() })
	return true
}

// freePort is a loopback port nothing listens on: one closed a moment ago.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func TestPortTaken(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	if !PortTaken(l.Addr().(*net.TCPAddr).Port) {
		t.Fatal("a listener's port is not taken")
	}
	if p := freePort(t); PortTaken(p) {
		t.Fatalf("closed port %d is taken", p)
	}
}

func TestNextFree(t *testing.T) {
	for range 20 {
		p := freePort(t)
		if p+3 > 65535 || !listen(t, p+1) || !listen(t, p+2) || PortTaken(p+3) {
			continue // another process holds one of them: try elsewhere
		}
		if got := NextFree(p); got != p+3 {
			t.Fatalf("NextFree(%d) = %d with %d and %d taken; want %d", p, got, p+1, p+2, p+3)
		}
		if got := NextFree(65535); got != 0 {
			t.Fatalf("NextFree(65535) = %d; want 0", got)
		}
		return
	}
	t.Fatal("no port with its next two free to bind in 20 tries")
}

func TestPortNumber(t *testing.T) {
	for s, want := range map[string]int{"1": 1, "4000": 4000, "65535": 65535} {
		if n, ok := PortNumber(s); !ok || n != want {
			t.Errorf("PortNumber(%q) = %d, %v", s, n, ok)
		}
	}
	for _, s := range []string{"", "0", "04000", "+4000", "-1", "65536", "99999", "4000 ", "abc", "1e3"} {
		if n, ok := PortNumber(s); ok || n != 0 {
			t.Errorf("PortNumber(%q) = %d, %v", s, n, ok)
		}
	}
}

// TestCompose: one docker compose verb, its lines said, bounded by stopBound
// with a fixed text, a failing exit named, a .env line cut after its number.
func TestCompose(t *testing.T) {
	if New("x").stopBound != 2*time.Minute {
		t.Fatalf("stopBound = %v, want 2m", New("x").stopBound)
	}
	log := filepath.Join(t.TempDir(), "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + `
echo 'Container x Stopped'
echo 'failed to read /x/.env: line 2: unexpected character "'"'"'" in variable name "sk-SECRET-x"'
`})
	h := New(t.TempDir())
	var said []string
	if err := h.Compose(context.Background(), func(l string) { said = append(said, l) }, "stop"); err != nil {
		t.Fatal(err)
	}
	if read(t, log) != "compose stop\n" || !slices.Equal(said, []string{"Container x Stopped", "failed to read /x/.env: line 2"}) {
		t.Fatalf("argv %q, said %q", read(t, log), said)
	}

	fakes(t, map[string]string{"docker": "exit 3\n"})
	if err := h.Compose(context.Background(), func(string) {}, "stop"); err == nil || err.Error() != "docker compose stop failed with exit 3" {
		t.Fatalf("exit 3: err = %v", err)
	}

	fakes(t, map[string]string{"docker": "exec /bin/sleep 5\n"})
	h.stopBound = 100 * time.Millisecond
	start := time.Now()
	if err := h.Compose(context.Background(), func(string) {}, "stop"); err == nil ||
		err.Error() != "docker compose stop was not done within 2 minutes" || time.Since(start) > 12*time.Second {
		t.Fatalf("bound: err = %v after %v", err, time.Since(start))
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Compose(ctx, func(string) {}, "stop"); err == nil || !errors.Is(err, context.Canceled) ||
		!strings.HasPrefix(err.Error(), "docker compose stop: ") {
		t.Fatalf("cancelled: err = %v", err)
	}
}

// TestSeeLogs: the last lines and the follow, each its argv; a follow left
// open is stopped at its bound with SIGINT to its group, which is no error.
func TestSeeLogs(t *testing.T) {
	if New("x").followBound != time.Hour {
		t.Fatalf("followBound = %v, want 1h", New("x").followBound)
	}
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\necho 'a line'\n"})
	h := New(t.TempDir())
	var said []string
	for _, follow := range []bool{false, true} {
		if timedOut, err := h.SeeLogs(context.Background(), func(l string) { said = append(said, l) }, follow); timedOut || err != nil {
			t.Fatalf("follow %v: timedOut %v, err %v", follow, timedOut, err)
		}
	}
	if read(t, log) != "compose logs --no-log-prefix --tail 100 stargaite\ncompose logs --no-log-prefix --follow --tail 0 stargaite\n" ||
		!slices.Equal(said, []string{"a line", "a line"}) {
		t.Fatalf("argv %q, said %q", read(t, log), said)
	}

	fakes(t, map[string]string{"docker": "exit 3\n"})
	if _, err := h.SeeLogs(context.Background(), func(string) {}, false); err == nil || err.Error() != "docker compose logs failed with exit 3" {
		t.Fatalf("exit 3: err = %v", err)
	}

	fakes(t, map[string]string{"docker": "exec /bin/sleep 5\n"})
	h.bound = 100 * time.Millisecond
	start := time.Now()
	if _, err := h.SeeLogs(context.Background(), func(string) {}, false); err == nil ||
		err.Error() != "docker compose logs did not answer within 100ms" || time.Since(start) > 3*time.Second {
		t.Fatalf("bound: err = %v after %v", err, time.Since(start))
	}

	sig := filepath.Join(logs, "sig")
	fakes(t, map[string]string{"docker": "trap 'echo INT >> " + sig + "; exit 130' INT\necho 'a followed line'\n/bin/sleep 60\n"})
	h.followBound = 200 * time.Millisecond
	start = time.Now()
	said = nil
	timedOut, err := h.SeeLogs(context.Background(), func(l string) { said = append(said, l) }, true)
	if !timedOut || err != nil || read(t, sig) != "INT\n" || !slices.Equal(said, []string{"a followed line"}) || time.Since(start) > 12*time.Second {
		t.Fatalf("bound: timedOut %v, err %v, sig %q, said %q, after %v", timedOut, err, read(t, sig), said, time.Since(start))
	}
}

// TestConfig: the image and the volume read from docker compose config,
// whose answer holds .env's values in clear: no error and no line quotes it.
func TestConfig(t *testing.T) {
	env := `"environment":{"K":"sk-SECRET-x"}`
	for _, tc := range []struct {
		name, answer  string
		code          int
		image, volume string
		err           string
	}{
		{"valid", `{"name":"proj","services":{"stargaite":{` + env + `,"image":"stargaite:local"}},"volumes":{"stargaite-data":{"name":"proj_stargaite-data"}}}`, 0,
			"stargaite:local", "proj_stargaite-data", ""},
		{"truncated", `{"name":"proj","services":{"stargaite":{` + env, 0, "", "", "docker compose config gave no JSON it could read"},
		{"no image", `{"name":"proj","services":{"stargaite":{` + env + `}},"volumes":{"stargaite-data":{"name":"v"}}}`, 0, "", "",
			"docker compose config names no image"},
		{"a flag for an image", `{"name":"proj","services":{"stargaite":{` + env + `,"image":"-f"}}}`, 0, "", "", "docker compose config names no image"},
		{"no volume name", `{"name":"proj","services":{"stargaite":{` + env + `,"image":"stargaite:local"}}}`, 0, "stargaite:local", "proj_stargaite-data", ""},
		{"no project", `{"services":{"stargaite":{` + env + `,"image":"stargaite:local"}}}`, 0, "", "", "docker compose config names no project"},
		{"exit 1", `{"name":"proj",` + env + `}`, 1, "", "", "docker compose config failed with exit 1"},
	} {
		log := filepath.Join(t.TempDir(), "argv")
		fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\necho 'sk-SECRET-x on stderr' >&2\nprintf '%s' '" + tc.answer + "'\nexit " + strconv.Itoa(tc.code) + "\n"})
		image, volume, err := New(t.TempDir()).Config(context.Background())
		if image != tc.image || volume != tc.volume || (err == nil) != (tc.err == "") || (err != nil && err.Error() != tc.err) {
			t.Errorf("%s: %q, %q, %v", tc.name, image, volume, err)
		}
		if read(t, log) != "compose config --format json\n" || (err != nil && strings.Contains(err.Error(), "sk-SECRET")) {
			t.Errorf("%s: argv %q, err %v", tc.name, read(t, log), err)
		}
	}

	fakes(t, map[string]string{"docker": "exec /bin/sleep 5\n"})
	h := New(t.TempDir())
	h.bound = 100 * time.Millisecond
	start := time.Now()
	if _, _, err := h.Config(context.Background()); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Errorf("bound: err = %v after %v", err, time.Since(start))
	}
}

// TestRemoveImage: a tag not there is not removed; one Docker refuses is
// said in Docker's words; never forced.
func TestRemoveImage(t *testing.T) {
	for _, tc := range []struct {
		name, inspect, rmi string
		want, log          string
		said               []string
	}{
		{"not there", "exit 1", "exit 9", "not there", "image inspect --format {{.Id}} x:1\n", nil},
		{"removed", "echo sha256:ab", "echo 'Untagged: x:1'", "removed", "image inspect --format {{.Id}} x:1\nrmi x:1\n", []string{"Untagged: x:1"}},
		{"refused", "echo sha256:ab", "echo 'conflict: unable to delete x:1 (must be forced)' >&2; exit 1", "refused",
			"image inspect --format {{.Id}} x:1\nrmi x:1\n", []string{"conflict: unable to delete x:1 (must be forced)"}},
	} {
		log := filepath.Join(t.TempDir(), "argv")
		fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\ncase \"$1\" in\nimage) " + tc.inspect + " ;;\nrmi) " + tc.rmi + " ;;\nesac\n"})
		var said []string
		got, err := New(t.TempDir()).RemoveImage(context.Background(), func(l string) { said = append(said, l) }, "x:1")
		if got != tc.want || err != nil || read(t, log) != tc.log || !slices.Equal(said, tc.said) || slices.Contains(strings.Fields(read(t, log)), "-f") {
			t.Errorf("%s: %q, %v, argv %q, said %q", tc.name, got, err, read(t, log), said)
		}
	}

	for _, at := range []string{"image", "rmi"} {
		fakes(t, map[string]string{"docker": "case \"$1\" in\n" + at + ") exec /bin/sleep 5 ;;\nimage) echo sha256:ab ;;\nesac\n"})
		h := New(t.TempDir())
		h.bound = 100 * time.Millisecond
		start := time.Now()
		if _, err := h.RemoveImage(context.Background(), func(string) {}, "x:1"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
			t.Errorf("bound at %s: err = %v after %v", at, err, time.Since(start))
		}
	}
}

func TestRemoveConsole(t *testing.T) {
	h := New(t.TempDir())
	console := filepath.Join(h.Dir, "bin", "stargaite-console")
	write(t, console, "x")
	if err := h.RemoveConsole(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(console); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the console is still there: %v", err)
	}
	if err := h.RemoveConsole(); err != nil {
		t.Fatalf("absent: %v", err)
	}
}

func TestKeepImage(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\n" +
		"case \"$1\" in compose) echo c0ffee;; inspect) echo \"sha256:0123abcd $FAKE_IMAGE\";; esac\n"})
	t.Setenv("FAKE_IMAGE", "stargaite:local")
	h := New(t.TempDir())
	image, err := h.KeepImage(context.Background())
	want := "compose ps -q stargaite\ninspect --format {{.Image}} {{.Config.Image}} c0ffee\ntag sha256:0123abcd stargaite:local-previous\n"
	if image != "stargaite:local" || err != nil || read(t, log) != want {
		t.Fatalf("image %q, err %v, argv %q", image, err, read(t, log))
	}
	_ = os.Remove(log)
	t.Setenv("FAKE_IMAGE", "-x")
	if _, err := h.KeepImage(context.Background()); err == nil || err.Error() != "the running image was not kept; nothing was changed" ||
		strings.Contains(read(t, log), "tag") {
		t.Fatalf("an image that reads as a flag: %v, argv %q", err, read(t, log))
	}
}

func TestComposeBuild(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$* STARGAITE_VERSION=$STARGAITE_VERSION" >> ` + log + "\n" +
		"[ -z \"$FAKE_FAIL\" ] && exit 0\ni=1; while [ $i -le 40 ]; do echo line $i; i=$((i+1)); done; exit 1\n"})
	h := New(t.TempDir())
	var said []string
	say := func(l string) { said = append(said, l) }
	if err := h.ComposeBuild(context.Background(), say, "v9"); err != nil || len(said) != 0 || read(t, log) != "compose build STARGAITE_VERSION=v9\n" {
		t.Fatalf("err %v, said %q, argv %q", err, said, read(t, log))
	}
	t.Setenv("FAKE_FAIL", "1")
	err := h.ComposeBuild(context.Background(), say, "v9")
	want := []string{"the build's last lines:"}
	for i := 11; i <= 40; i++ {
		want = append(want, "line "+strconv.Itoa(i))
	}
	if err == nil || err.Error() != "docker compose build failed or was interrupted" || !slices.Equal(said, want) {
		t.Fatalf("err %v, said %q", err, said)
	}
}

// TestPull: the release's image is pulled by its digest, tagged as the image
// compose config names, then its digest's name removed, each a change; a
// failed removal is no error; a pull or a tag that fails removes nothing.
func TestPull(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$*" >> ` + log + "\n" +
		"case \"$1\" in compose) echo '{\"name\":\"c\",\"services\":{\"stargaite\":{\"image\":\"my:img\"}}}';; pull) exit \"${FAKE_FAIL:-0}\";;\n" +
		"tag) exit \"${FAKE_TAG:-0}\";; rmi) exit \"${FAKE_RMI:-0}\";; esac\n"})
	h, changes := New(t.TempDir()), 0
	h.OnChange(func() { changes++ })
	h.Release = "ghcr.io/o/r@sha256:" + strings.Repeat("a", 64)
	want := "compose config --format json\npull --quiet " + h.Release + "\ntag " + h.Release + " my:img\nrmi " + h.Release + "\n"
	if err := h.Pull(context.Background(), func(string) {}); err != nil || read(t, log) != want || changes != 3 {
		t.Fatalf("err %v, %d changes, argv %q", err, changes, read(t, log))
	}
	_ = os.Remove(log)
	t.Setenv("FAKE_RMI", "1")
	if err := h.Pull(context.Background(), func(string) {}); err != nil || read(t, log) != want {
		t.Fatalf("a failed removal of the digest's name: %v, argv %q", err, read(t, log))
	}
	_ = os.Remove(log)
	t.Setenv("FAKE_TAG", "1")
	if err := h.Pull(context.Background(), func(string) {}); err == nil || err.Error() != "docker tag failed or was interrupted" ||
		strings.Contains(read(t, log), "rmi") {
		t.Fatalf("a failed tag: %v, argv %q", err, read(t, log))
	}
	_ = os.Remove(log)
	t.Setenv("FAKE_FAIL", "1")
	if err := h.Pull(context.Background(), func(string) {}); err == nil || err.Error() != "docker pull of "+h.Release+" failed or was interrupted" ||
		strings.Contains(read(t, log), "tag") || strings.Contains(read(t, log), "rmi") {
		t.Fatalf("a failed pull: %v, argv %q", err, read(t, log))
	}
}

func TestExportConsole(t *testing.T) {
	logs := t.TempDir()
	log := filepath.Join(logs, "argv")
	fakes(t, map[string]string{"docker": `echo "$* VERSION=$VERSION DOCKER_BUILDKIT=$DOCKER_BUILDKIT" >> ` + log + "\n" +
		"[ -z \"$FAKE_SLOW\" ] || exec /bin/sleep 60\n"})
	h := New(t.TempDir())
	if err := h.ExportConsole(context.Background(), func(string) {}, "v9"); err != nil ||
		read(t, log) != "build --quiet --build-arg VERSION --target console --output type=local,dest=bin . VERSION=v9 DOCKER_BUILDKIT=1\n" {
		t.Fatalf("err %v, argv %q", err, read(t, log))
	}
	t.Setenv("FAKE_SLOW", "1")
	h.ShortenWaits(100 * time.Millisecond)
	start := time.Now()
	err := h.ExportConsole(context.Background(), func(string) {}, "v9")
	if err == nil || err.Error() != "docker build of the console was not done within 20 minutes" || time.Since(start) > 12*time.Second {
		t.Fatalf("err %v after %v", err, time.Since(start))
	}
}
