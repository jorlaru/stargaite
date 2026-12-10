// Command live checks the presets against their live providers, for the
// workflow live-presets.yml (docs/design/phase-8.md section 8). It has two
// steps, each run by its own job:
//
//	live plan     the presets named in $PRESETS (default: every preset that is
//	              not local), checked against the catalog and refused above 18;
//	              the calls stated; the matrix of the preset jobs written to
//	              $GITHUB_OUTPUT. It calls nothing.
//	live preset   one preset, $LIVE_PRESET, with its key in $LIVE_KEY, its
//	              model in $LIVE_MODEL and, optionally, its base URL in
//	              $LIVE_BASE_URL: serve on an empty data directory, providers
//	              add, targets add, one targets verify, then TestUsage of
//	              tests/contract. Three calls, stated before the first, each
//	              capped at 16 output tokens; nothing runs twice.
//
// Both append what they print as a table to $GITHUB_STEP_SUMMARY when it is
// set. A preset without its key or its model, one with no fixed base URL and
// none given, and a local one are skipped, never failed. The key goes only to
// the two processes that call the provider, in their environment, and is
// never printed. The log and the summary are public, and a provider's own
// text can name the account or show the key partly masked, which no
// redaction matches: of a failed call only the status and the error's type,
// code and param are printed, never the provider's message.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jorlaru/stargaite/internal/presets"
)

const (
	maxPresets = 18 // 54 calls
	calls      = 3  // one by targets verify, two by TestUsage
	outputCap  = "16"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Getenv, os.Stdout))
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "plan":
		return plan(getenv, stdout)
	case len(args) > 0 && args[0] == "preset":
		return preset(ctx, args[1:], getenv, stdout)
	}
	_, _ = fmt.Fprintln(stdout, "usage: live plan | live preset -stargaite <binary> -contract <test binary> [-dry] [-timeout <duration>]")
	return 2
}

// row is one line of the result table.
type row struct{ preset, model, verify, usage, result string }

// out prints to standard output and to the step summary, with the key
// replaced wherever it appears.
type out struct {
	stdout  io.Writer
	summary string // the file of $GITHUB_STEP_SUMMARY, or ""
	key     string
}

func (o out) redact(s string) string {
	if o.key == "" {
		return s
	}
	return strings.ReplaceAll(s, o.key, "[redacted]")
}

// say prints a line to standard output only.
func (o out) say(format string, args ...any) {
	_, _ = fmt.Fprint(o.stdout, o.redact(fmt.Sprintf(format, args...)))
}

// state prints a line to standard output and appends it to the summary at
// once, so the summary holds it before the next step runs.
func (o out) state(format string, args ...any) error {
	text := o.redact(fmt.Sprintf(format, args...))
	_, _ = fmt.Fprint(o.stdout, text)
	if o.summary == "" {
		return nil
	}
	f, err := os.OpenFile(o.summary, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

// table states rows under their header.
func (o out) table(rows ...row) error {
	cell := func(s string) string { return strings.ReplaceAll(cmp.Or(s, "-"), "|", `\|`) }
	text := "\n| preset | model | verify | usage | result |\n|---|---|---|---|---|\n"
	for _, r := range rows {
		text += "| " + strings.Join([]string{cell(r.preset), cell(r.model), cell(r.verify), cell(r.usage), cell(r.result)}, " | ") + " |\n"
	}
	return o.state("%s", text)
}

func find(name string) (presets.Preset, bool) {
	i := slices.IndexFunc(presets.Catalog, func(p presets.Preset) bool { return p.Name == name })
	if i < 0 {
		return presets.Preset{}, false
	}
	return presets.Catalog[i], true
}

// local is a preset with no credential: it serves on the user's own host.
func local(p presets.Preset) bool { return p.APIKeyEnv == "" }

// plan checks the presets selected, states the calls and writes the matrix.
// More than 18 presets, counted as given and again once the default is
// taken, or a name not in the catalog, is refused before anything is written
// to $GITHUB_OUTPUT, so no preset job runs.
func plan(getenv func(string) string, stdout io.Writer) int {
	o := out{stdout: stdout, summary: getenv("GITHUB_STEP_SUMMARY")}
	given := strings.FieldsFunc(getenv("PRESETS"), func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	if len(given) > maxPresets {
		o.say("refused: %d presets selected, at most %d (%d calls)\n", len(given), maxPresets, maxPresets*calls)
		return 1
	}
	var names []string
	for _, n := range given {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		for _, p := range presets.Catalog {
			if !local(p) {
				names = append(names, p.Name)
			}
		}
	}
	type entry struct {
		Preset string `json:"preset"`
		Env    string `json:"env"` // the preset's part of its secret's and variables' names
	}
	matrix := []entry{}
	var skipped []row
	for _, n := range names {
		p, ok := find(n)
		switch {
		case !ok:
			o.say("refused: %q is not a preset; stargaite providers presets lists them\n", n)
			return 2
		case local(p):
			skipped = append(skipped, row{preset: n, result: "skipped: local"})
		default:
			matrix = append(matrix, entry{n, strings.ToUpper(n)})
		}
	}
	if len(matrix) > maxPresets {
		o.say("refused: %d presets selected, at most %d (%d calls)\n", len(matrix), maxPresets, maxPresets*calls)
		return 1
	}
	err := o.state("Presets selected: %d. At most %d × %d = %d calls, %d for each preset whose secret and model are set; "+
		"one without them is skipped and calls nothing.\n", len(matrix), calls, len(matrix), calls*len(matrix), calls)
	if err == nil && len(skipped) > 0 {
		err = o.table(skipped...)
	}
	if err == nil {
		err = output(stdout, getenv("GITHUB_OUTPUT"), matrix, len(matrix))
	}
	if err != nil {
		o.say("plan: %v\n", err)
		return 1
	}
	return 0
}

// output appends the matrix and its size to the file of $GITHUB_OUTPUT, or
// prints them when it is unset.
func output(stdout io.Writer, file string, matrix any, count int) error {
	b, err := json.Marshal(matrix)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("matrix=%s\ncount=%d\n", b, count)
	if file == "" {
		_, err = io.WriteString(stdout, text)
		return err
	}
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

// check is what one preset's run needs.
type check struct {
	bin, contract    string
	dry              bool
	p                presets.Preset
	key, model, base string
	dir              string // the run's temporary directory, data directory included
	o                out
}

// preset checks one preset. It exits 0 when the preset passed or was
// skipped, 1 when it failed and 2 when it was refused before any call.
func preset(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) int {
	fs := flag.NewFlagSet("live preset", flag.ContinueOnError)
	fs.SetOutput(stdout)
	bin := fs.String("stargaite", "", "the stargaite binary")
	contract := fs.String("contract", "", "the test binary of tests/contract (go test -c)")
	dry := fs.Bool("dry", false, "for the tests: $LIVE_BASE_URL must be a mock provider on http://127.0.0.1, which the provider may then reach")
	timeout := fs.Duration("timeout", 6*time.Minute, "the longest the preset may take, below the job's 10 minutes")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 || *bin == "" || *contract == "" {
		_, _ = fmt.Fprintln(stdout, "usage: live preset -stargaite <binary> -contract <test binary> [-dry] [-timeout <duration>]")
		return 2
	}
	c := check{bin: *bin, contract: *contract, dry: *dry, key: getenv("LIVE_KEY"), model: getenv("LIVE_MODEL"), base: getenv("LIVE_BASE_URL")}
	c.o = out{stdout: stdout, summary: getenv("GITHUB_STEP_SUMMARY"), key: c.key}
	name := getenv("LIVE_PRESET")
	p, ok := find(name)
	if !ok {
		c.o.say("refused: %q is not a preset\n", name)
		return 2
	}
	c.p = p
	r := row{preset: p.Name, model: c.model}
	env := "STARGAITE_LIVE_" + strings.ToUpper(p.Name)
	skip := ""
	switch {
	case local(p):
		skip = "local"
	case c.key == "":
		skip = "no secret " + env + "_KEY"
	case c.model == "":
		skip = "no variable " + env + "_MODEL"
	case p.BaseURL == "" && c.base == "":
		skip = "no fixed base URL and no variable " + env + "_BASE_URL"
	}
	if skip != "" {
		r.result = "skipped: " + skip
		if err := errors.Join(c.o.state("%s: 0 calls, %s\n", p.Name, r.result), c.o.table(r)); err != nil {
			c.o.say("%v\n", err)
			return 1
		}
		return 0
	}
	if c.key != strings.TrimSpace(c.key) || strings.ContainsFunc(c.key, unicode.IsControl) {
		// HTTP trims a header, so the provider would get a key no redaction matches.
		c.o.say("refused: LIVE_KEY has leading or trailing whitespace or a control character\n")
		return 2
	}
	if len(c.model) > 200 || strings.ContainsFunc(c.model, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		c.o.say("refused: the model %q is not one model id\n", c.model)
		return 2
	}
	if u, err := url.Parse(c.base); c.dry && (err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1") {
		c.o.say("refused: -dry needs LIVE_BASE_URL on http://127.0.0.1\n")
		return 2
	}
	if err := c.o.state("%s: %d calls, each capped at %s output tokens: 1 by targets verify, 2 by TestUsage of tests/contract\n",
		p.Name, calls, outputCap); err != nil {
		c.o.say("%v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "stargaite-live-")
	if err != nil {
		c.o.say("%v\n", err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	c.dir = dir

	r.verify, r.usage = "failed", "not run"
	block, failed := c.verify(ctx)
	if failed == "" {
		r.verify = "passed"
		if failed = c.usage(ctx, block); failed == "" {
			r.usage = "passed"
		} else {
			r.usage = "failed"
		}
	}
	r.result = "passed"
	if failed != "" {
		r.result = "failed: " + failed
	}
	if err := c.o.table(r); err != nil {
		c.o.say("%v\n", err)
		return 1
	}
	if failed != "" {
		return 1
	}
	return 0
}

// verify starts serve on an empty data directory, with the key in the
// preset's api_key_env and nothing else in its environment, and runs the
// CLI against it: the preset as the CLI shows it, providers add, targets add
// with no reasoning level, so targets verify makes one call. Only verify
// reaches the provider: its answer is printed through verified. It answers
// the preset as the CLI showed it, or what failed.
func (c check) verify(ctx context.Context) (map[string]json.RawMessage, string) {
	data := filepath.Join(c.dir, "data")
	sctx, stop := context.WithCancel(ctx)
	serve := exec.CommandContext(sctx, c.bin, "serve", "--data-dir", data, "--listen", "127.0.0.1:0", "--admin-listen", "127.0.0.1:0")
	serve.Env = []string{c.p.APIKeyEnv + "=" + c.key}
	logs, err := serve.StderrPipe()
	if err == nil {
		err = serve.Start()
	}
	if err != nil {
		stop()
		c.o.say("serve: %v\n", err)
		return nil, "serve"
	}
	ready := make(chan string, 1)
	drained := make(chan struct{})
	var log bytes.Buffer
	go func() {
		defer close(drained)
		for lines := bufio.NewScanner(logs); lines.Scan(); {
			log.Write(append(lines.Bytes(), '\n'))
			var line struct {
				Msg   string
				Admin string `json:"admin_addr"`
			}
			if json.Unmarshal(lines.Bytes(), &line) == nil && line.Msg == "ready" {
				select {
				case ready <- line.Admin:
				default:
				}
			}
		}
	}()
	defer func() {
		stop()
		<-drained
		_ = serve.Wait()
	}()
	var admin string
	select {
	case admin = <-ready:
	case <-drained:
	case <-time.After(30 * time.Second):
	}
	if admin == "" {
		stop()
		<-drained
		c.o.say("serve did not get ready:\n%s", log.String())
		return nil, "serve"
	}

	cli := func(args ...string) ([]byte, bool) {
		cmd := exec.CommandContext(ctx, c.bin, args...)
		cmd.Env = []string{"STARGAITE_ADMIN_URL=http://" + admin, "STARGAITE_DATA_DIR=" + data}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			c.o.say("stargaite %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
			return stdout.Bytes(), false
		}
		return stdout.Bytes(), true
	}
	shown, ok := cli("providers", "presets", "--json")
	var list struct {
		Presets []map[string]json.RawMessage `json:"presets"`
	}
	if !ok || json.Unmarshal(shown, &list) != nil {
		return nil, "providers presets"
	}
	i := slices.IndexFunc(list.Presets, func(m map[string]json.RawMessage) bool { return string(m["name"]) == `"`+c.p.Name+`"` })
	if i < 0 {
		c.o.say("providers presets does not show %s\n", c.p.Name)
		return nil, "providers presets"
	}
	add := []string{"providers", "add", c.p.Name, "--preset", c.p.Name}
	if c.base != "" {
		add = append(add, "--base-url", c.base)
	}
	if c.dry {
		add = append(add, "--allow-private-network")
	}
	target := c.p.Name + "/" + c.model
	if _, ok := cli(add...); !ok {
		return nil, "providers add"
	}
	if _, ok := cli("targets", "add", target, "--kind", "chat"); !ok {
		return nil, "targets add"
	}
	answer, ok := cli("targets", "verify", target, "--max-output-tokens", outputCap)
	c.o.say("%s", verified(answer))
	if !ok {
		return nil, "targets verify"
	}
	return list.Presets[i], ""
}

// usage runs TestUsage of tests/contract, and nothing else of it, with its
// variables derived from the preset as the CLI showed it: the protocol, the
// base URL, the target's output_cap_param and every other member of the
// provider block. It answers what failed, or "".
func (c check) usage(ctx context.Context, block map[string]json.RawMessage) string {
	var protocol string
	var defaults struct {
		OutputCapParam string `json:"output_cap_param"`
	}
	_ = json.Unmarshal(block["protocol"], &protocol)
	_ = json.Unmarshal(block["target_defaults"], &defaults)
	base := c.base
	if base == "" {
		base = c.p.BaseURL
	}
	target := "{ kind: chat }"
	if defaults.OutputCapParam != "" {
		target = "{ kind: chat, output_cap_param: " + defaults.OutputCapParam + " }"
	}
	var members []string
	for _, k := range slices.Sorted(maps.Keys(block)) {
		var v bytes.Buffer
		if slices.Contains([]string{"name", "untested", "protocol", "base_url", "api_key_env", "billing"}, k) || json.Compact(&v, block[k]) != nil {
			continue
		}
		members = append(members, fmt.Sprintf("%q: %s", k, v.String()))
	}
	if c.dry {
		members = append(members, `"allow_private_network": true`)
	}
	cmd := exec.CommandContext(ctx, c.contract, "-test.run", "^TestUsage$", "-test.count", "1", "-test.v")
	cmd.Env = []string{
		"TMPDIR=" + c.dir,
		"STARGAITE_CONTRACT_BASE_URL=" + base,
		"STARGAITE_CONTRACT_API_KEY=" + c.key,
		"STARGAITE_CONTRACT_MODEL=" + c.model,
		"STARGAITE_CONTRACT_PROTOCOL=" + protocol,
		"STARGAITE_CONTRACT_TARGET=" + target,
		"STARGAITE_CONTRACT_PROVIDER=" + strings.Join(members, ", "),
		"STARGAITE_CONTRACT_MAX_OUTPUT_TOKENS=" + outputCap,
	}
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	c.o.say("%s", tested(b.String()))
	// A skipped TestUsage also exits 0: only its PASS line counts.
	if err != nil || !strings.Contains(b.String(), "--- PASS: TestUsage") {
		return "TestUsage"
	}
	return ""
}

// verified is the answer of targets verify without the provider's text: its
// error cut to the code, its provider line to the error's type, code and
// param (fields), its cause line to the same three, each re-checked, any
// other line it may gain dropped. The provider's text is
// what the gateway kept of the answer, its error's message, redacted and cut:
// the fields are found only when that message is itself an error in JSON, as
// a proxy may wrap one. They follow the code too, for a 400, whose text is
// the error's message.
func verified(answer []byte) string {
	var b strings.Builder
	for line := range strings.Lines(string(answer)) {
		name, rest, _ := strings.Cut(line, " ")
		switch name {
		case "effort", "sent", "status", "reasoning", "output", "body", "verified:", "failed:", "\n":
			b.WriteString(line)
		case "error":
			r := strings.TrimSpace(rest)
			if u, err := strconv.Unquote(r); err == nil {
				r = u
			}
			code, text, _ := strings.Cut(r, ":")
			if t, c, p, ok := fields(text); ok {
				code += fmt.Sprintf(" type=%s code=%s param=%s", t, c, p)
			}
			b.WriteString("error       " + code + "\n")
		case "cause":
			b.WriteString("cause      ")
			for f := range strings.FieldsSeq(rest) {
				k, v, _ := strings.Cut(f, "=")
				if k == "type" || k == "code" || k == "param" {
					if !shown.MatchString(v) {
						v = "?"
					}
					b.WriteString(" " + k + "=" + v)
				}
			}
			b.WriteString("\n")
		case "provider":
			if t, c, p, ok := fields(strings.TrimSpace(rest)); ok {
				_, _ = fmt.Fprintf(&b, "provider    type=%s code=%s param=%s\n", t, c, p)
			} else {
				b.WriteString("provider    (message not printed: the log is public)\n")
			}
		}
	}
	return b.String()
}

// shown is a value of the provider's error that may be printed: an enum or a
// parameter name, never a sentence that could name the account.
var shown = regexp.MustCompile(`^[A-Za-z0-9_.:\[\]-]{1,64}$`)

// member is a type, code or param of an error in JSON that may be cut short:
// a string, a number or null.
var member = regexp.MustCompile(`"(type|code|param)"\s*:\s*("(?:[^"\\]|\\.)*"|-?[0-9]+|null)`)

// fields is the type, code and param of the error in text, JSON or JSON cut
// short, each "?" unless shown; ok says one was found. text may be quoted,
// as the CLI prints a text with a control character in it. Only the members
// after "error" count, so that Anthropic's "type": "error" is not taken.
func fields(text string) (t, c, p string, ok bool) {
	if s, err := strconv.Unquote(text); err == nil {
		text = s
	}
	if i := strings.Index(text, `"error"`); i >= 0 {
		text = text[i:]
	} else {
		return "?", "?", "?", false
	}
	found := map[string]string{}
	for _, m := range member.FindAllStringSubmatch(text, -1) {
		if _, seen := found[m[1]]; seen || m[2] == "null" {
			continue
		}
		v := m[2]
		if s, err := strconv.Unquote(v); err == nil {
			v = s
		}
		found[m[1]] = v
	}
	value := func(k string) string {
		if v, has := found[k]; has && shown.MatchString(v) {
			return v
		}
		return "?"
	}
	return value("type"), value("code"), value("param"), len(found) > 0
}

// located is a message of a test, after its file and line.
var located = regexp.MustCompile(`^\s+\w+\.go:\d+: `)

// tested is the output of the contract test without the provider's text:
// the lines of go test, and each message cut before the answer it quotes,
// which starts with "{", the answer's error type, code and param kept, as
// fields finds them. Any other
// line, such as the rest of a message over several lines, is counted only.
func tested(output string) string {
	var b strings.Builder
	dropped := 0
	for line := range strings.Lines(output) {
		switch {
		case strings.HasPrefix(line, "=== ") || strings.HasPrefix(line, "--- ") || line == "PASS\n" || line == "FAIL\n":
			b.WriteString(line)
		case located.MatchString(line):
			text, answer, quoted := strings.Cut(strings.TrimSuffix(line, "\n"), "{")
			b.WriteString(text)
			if quoted {
				t, c, p, _ := fields("{" + answer)
				_, _ = fmt.Fprintf(&b, "[answer not printed: error type %q, code %q, param %q]", t, c, p)
			}
			b.WriteString("\n")
		default:
			dropped++
		}
	}
	if dropped > 0 {
		_, _ = fmt.Fprintf(&b, "(%d more lines not printed: the log is public)\n", dropped)
	}
	return b.String()
}
