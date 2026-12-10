package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode/utf8"

	"github.com/jorlaru/stargaite/internal/config"
	"github.com/jorlaru/stargaite/internal/domain"
)

const (
	defaultAdminURL = "http://127.0.0.1:4001"
	// requestTimeout is above the admin listener's write timeout, so the
	// server, not the client, ends a slow call.
	requestTimeout = 90 * time.Second
	// codeUnreachable is the CLI's own error code when the admin API cannot
	// be reached, so --json output stays one JSON object (design section 13,
	// point 10).
	codeUnreachable = "admin_unreachable"
)

// client follows no redirect and ignores the proxy variables (design section
// 13, point 23): the admin key goes to the admin URL only.
var client = &http.Client{
	Timeout:       requestTimeout,
	Transport:     direct(),
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// untimed is client without its timeout, for a command whose server bounds
// the call by a longer write deadline of its own (backup: 15 minutes;
// targets verify: k × (total_ms + 5 s) for k calls).
var untimed = &http.Client{Transport: client.Transport, CheckRedirect: client.CheckRedirect}

func direct() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}

// fill puts the value of a body flag at its path. "--flag=" sends null, which
// a merge patch reads as "clear" (design section 13, point 20), and so does
// the empty value of a pair, for that entry alone. The row, not the text,
// fixes the type of a scalar.
func fill(body map[string]any, f flagSpec, v string) error {
	path := slices.Clip(strings.Split(f.path, "."))
	if v == "" {
		// A key's models is required, so its null would always be refused:
		// "--model=" empties the list instead, which stops the key.
		var empty any
		if f.kind == kindList && f.path == "models" {
			empty = []any{}
		}
		put(body, path, empty)
		return nil
	}
	switch f.kind {
	case kindAll:
		if v != "true" {
			return fmt.Errorf("takes no value")
		}
		appendTo(body, path, "*")
	case kindString:
		put(body, path, v)
	case kindFile:
		put(body, path, textFile(v))
	case kindBool:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("%q is not true or false", v)
		}
		put(body, path, b)
	case kindNumber:
		if !number(v) {
			return fmt.Errorf("%q is not a number", v)
		}
		put(body, path, jsontext.Value(v))
	case kindTypedPairs, kindStringPairs:
		// A merge patch cannot clear a whole block and set one of its
		// entries, so a pair after "--flag=" is refused, never dropped.
		if prev, set := parent(body, path)[path[len(path)-1]]; set && prev == nil {
			return fmt.Errorf("a pair cannot follow the empty value, which clears the whole block")
		}
		for _, pair := range strings.Split(v, ",") {
			name, value, ok := strings.Cut(pair, "=")
			if !ok || name == "" {
				return fmt.Errorf("%q is not name=value", pair)
			}
			var typed any = value
			switch raw := jsontext.Value(value); {
			case value == "":
				typed = nil
			case f.kind == kindTypedPairs && raw.IsValid() && strings.ContainsRune("0tf", rune(raw.Kind())):
				typed = raw
			}
			put(body, append(path, name), typed)
		}
	case kindQuota:
		window, limit, _ := strings.Cut(v, ":")
		unit, n, ok := strings.Cut(limit, "=")
		if !ok || window == "" || unit == "" || !number(n) {
			return fmt.Errorf("%q is not <window>:<unit>=<number>", v)
		}
		appendTo(body, path, map[string]any{"window": window, unit: jsontext.Value(n)})
	case kindPair:
		name, value, ok := strings.Cut(v, "=")
		if !ok || name == "" {
			return fmt.Errorf("%q is not name=value", v)
		}
		if prev, set := parent(body, path)[path[len(path)-1]]; set && prev == nil {
			return fmt.Errorf("a pair cannot follow the empty value, which clears the whole block")
		}
		var typed any = value
		if value == "" {
			typed = nil
		}
		put(body, append(path, name), typed)
	case kindTwo:
		a, b, ok := strings.Cut(v, ":")
		if !ok || a == "" || b == "" {
			return fmt.Errorf("%q is not <first>:<second>", v)
		}
		put(body, path, []any{a, b})
	case kindList:
		appendTo(body, path, v)
	case kindRaw:
		if !jsontext.Value(v).IsValid() {
			return fmt.Errorf("%q is not one JSON value", v)
		}
		put(body, path, jsontext.Value(v))
	}
	return nil
}

// appendTo appends v to the list at path. The first value given starts a new
// list, so a list is replaced whole, and one given after "--flag=" replaces
// that null.
func appendTo(body map[string]any, path []string, v any) {
	list, _ := parent(body, path)[path[len(path)-1]].([]any)
	put(body, path, append(list, v))
}

func number(v string) bool {
	raw := jsontext.Value(v)
	return raw.IsValid() && raw.Kind() == '0'
}

// put sets the member at path, making the objects on the way.
func put(body map[string]any, path []string, v any) {
	parent(body, path)[path[len(path)-1]] = v
}

// parent returns the object that holds the member at path, making the
// objects on the way.
func parent(body map[string]any, path []string) map[string]any {
	for _, name := range path[:len(path)-1] {
		next, ok := body[name].(map[string]any)
		if !ok {
			next = map[string]any{}
			body[name] = next
		}
		body = next
	}
	return body
}

// call sends the one request of a command and prints the answer, through
// rowRender when it is not nil; save, when it is not nil, takes a 2xx
// answer instead. With save, or long, the request goes without the client
// timeout.
func call(ctx context.Context, name string, in input, method, path string, body any, rowRender func(io.Writer, []byte) error,
	save func(input, *http.Response, io.Writer) error, long bool, stdout, stderr io.Writer) int {
	base := cmp.Or(*in.flags["admin-url"], in.getenv("STARGAITE_ADMIN_URL"), defaultAdminURL)
	if u, err := url.Parse(base); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		say(stderr, "%s: the admin URL %q is not an http or https URL\n", name, base)
		return exitUsage
	}

	var data []byte
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case yamlFile:
		if b == "" {
			say(stderr, "%s: -f <file> is required\n", name)
			return exitUsage
		}
		// yamlFile is apply's body, and only apply declares --dry-run. apply
		// replaces each resource it names whole (OPS-3), so a pipe cut short
		// would reset the fields of the resource at the cut. An input above
		// the size bound is left to the size check, which names the cause.
		var err error
		data, err = readInput(in, string(b))
		if err == nil && b == "-" && !*in.bools["dry-run"] && len(data) <= config.MaxYAMLBytes && !complete(data) {
			err = fmt.Errorf("%w: apply -f - publishes only a whole document, whose last line is the YAML end marker ..., as export writes it: "+
				"add the line, apply a file, or give --dry-run", errUsage)
		}
		if errors.Is(err, errUsage) {
			say(stderr, "%s: %v\n", name, err)
			return exitUsage
		} else if err != nil {
			return failed(name, in, domain.NewError(domain.CodeInvalidRequest, "the file was not read: "+err.Error()), stdout, stderr)
		}
		contentType = "application/yaml"
	default:
		// A file a body flag names is read now: like -f, one that cannot be
		// read is a failure, not a wrong usage.
		if m, ok := b.(map[string]any); ok {
			for k, v := range m {
				f, ok := v.(textFile)
				if !ok {
					continue
				}
				text, err := readInput(in, string(f))
				if errors.Is(err, errUsage) {
					say(stderr, "%s: %v\n", name, err)
					return exitUsage
				}
				if err == nil && !utf8.Valid(text) {
					err = fmt.Errorf("%s is not UTF-8 text", f)
				}
				if err != nil {
					return failed(name, in, domain.NewError(domain.CodeInvalidRequest, "the file was not read: "+err.Error()), stdout, stderr)
				}
				m[k] = string(text)
			}
		}
		var err error
		if data, err = config.Encode(b); err != nil {
			return failed(name, in, domain.NewError(domain.CodeInternalError, err.Error()), stdout, stderr)
		}
	}

	key := in.getenv("STARGAITE_ADMIN_KEY")
	if key == "" {
		dir := cmp.Or(*in.flags["data-dir"], in.getenv("STARGAITE_DATA_DIR"), "./data")
		file, err := readFile(filepath.Join(dir, "admin.key"))
		if err != nil {
			return failed(name, in, unreachable("no admin key: STARGAITE_ADMIN_KEY is unset and "+err.Error()), stdout, stderr)
		}
		key = strings.TrimSpace(string(file))
	}

	if save != nil {
		// Ctrl-C or a SIGTERM ends the transfer as an error, so the part
		// is removed instead of dying with the process.
		var stop context.CancelFunc
		ctx, stop = signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(base, "/")+"/admin/v1"+path, bytes.NewReader(data))
	if err != nil {
		return failed(name, in, unreachable(err.Error()), stdout, stderr)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if data != nil {
		req.Header.Set("Content-Type", contentType)
	}
	c := client
	if save != nil || long {
		c = untimed
	}
	resp, err := c.Do(req)
	if err != nil {
		return failed(name, in, unreachable(err.Error()), stdout, stderr)
	}
	defer func() { _ = resp.Body.Close() }()
	if save != nil && resp.StatusCode/100 == 2 {
		if err := save(in, resp, stdout); err != nil {
			return failed(name, in, domain.NewError(domain.CodeInternalError, err.Error()), stdout, stderr)
		}
		return exitOK
	}
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return failed(name, in, unreachable(err.Error()), stdout, stderr)
	}
	return show(name, in, resp, answer, rowRender, stdout, stderr)
}

func unreachable(message string) *domain.Error {
	return &domain.Error{Message: "the admin API was not reached: " + message, Type: "api_error", Code: codeUnreachable}
}

// failed reports an error found on this side of the call: in the envelope
// with --json, so the output stays JSON, and as a message otherwise.
func failed(name string, in input, e *domain.Error, stdout, stderr io.Writer) int {
	if in.json {
		data, _ := json.Marshal(struct {
			Error *domain.Error `json:"error"`
		}{e})
		_, _ = stdout.Write(append(data, '\n'))
	} else {
		say(stderr, "%s: %s\n", name, printable(e.Message))
	}
	return exitFailure
}

// show prints an answer: the body unchanged with --json, otherwise rendered
// for a person, through the row's own renderer when it has one, an error on
// stderr. A 2xx answer is exit 0, unless it holds error findings, as validate
// does on an invalid configuration, or ok false, as a failed targets verify.
func show(name string, in input, resp *http.Response, answer []byte, rowRender func(io.Writer, []byte) error, stdout, stderr io.Writer) int {
	var findings struct {
		Findings []domain.Finding `json:"findings"`
		Outcome  string           `json:"outcome"` // of telemetry test
		OK       *bool            `json:"ok"`      // of targets verify
	}
	_ = json.Unmarshal(answer, &findings) // only the findings, outcome and ok of a success matter here
	ok := resp.StatusCode/100 == 2
	code := exitOK
	if !ok || slices.ContainsFunc(findings.Findings, func(f domain.Finding) bool { return f.Severity == domain.SeverityError }) ||
		findings.Outcome != "" && findings.Outcome != "accepted" || findings.OK != nil && !*findings.OK {
		code = exitFailure
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	switch {
	case in.json:
		_, _ = stdout.Write(answer)
	case !ok:
		var e struct {
			Error domain.Error `json:"error"`
		}
		if json.Unmarshal(answer, &e) != nil || e.Error.Message == "" {
			say(stderr, "%s: %s: %s\n", name, resp.Status, printable(string(answer)))
			break
		}
		say(stderr, "%s: %s\n", name, printable(e.Error.Message))
		for _, f := range e.Error.Findings {
			say(stderr, "%s\n", findingLine(f))
		}
	case mediaType != "application/json" || !jsontext.Value(answer).IsValid():
		_, _ = stdout.Write(answer) // the YAML of export
	default:
		if rowRender == nil {
			rowRender = func(w io.Writer, v []byte) error { return render(w, "", v) }
		}
		if err := rowRender(stdout, answer); err != nil {
			say(stderr, "%s: %v\n", name, err)
			return exitFailure
		}
	}
	return code
}

// render prints a JSON value for a person: an object as "name: value" lines
// in name order, a nested member under its dotted name, a list of objects as
// a table and any other list on one line. Text is quoted when it holds a
// control character, so the server's answer sends nothing to the terminal.
func render(w io.Writer, name string, v jsontext.Value) error {
	switch v.Kind() {
	case '{':
		var m map[string]jsontext.Value
		if err := json.Unmarshal(v, &m); err != nil {
			return err
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			if name == "" && k == "secrets" && m[k].Kind() == '{' {
				// The tokens a change issued: each on a line of its own.
				var tokens map[string]string
				if err := json.Unmarshal(m[k], &tokens); err != nil {
					return err
				}
				for _, key := range slices.Sorted(maps.Keys(tokens)) {
					say(w, "secrets.%s (shown once, never again):\n%s\n", printable(key), printable(tokens[key]))
				}
				continue
			}
			if err := render(w, strings.TrimPrefix(name+"."+k, "."), m[k]); err != nil {
				return err
			}
		}
		return nil
	case '[':
		var list []jsontext.Value
		if err := json.Unmarshal(v, &list); err != nil {
			return err
		}
		if len(list) > 0 && !slices.ContainsFunc(list, func(e jsontext.Value) bool { return e.Kind() != '{' }) {
			return table(w, name, list)
		}
		cells := []string{"-"}
		if len(list) > 0 {
			cells = cells[:0]
		}
		for _, e := range list {
			cells = append(cells, cell(e))
		}
		say(w, "%s: %s\n", printable(name), strings.Join(cells, ", "))
		return nil
	}
	say(w, "%s: %s\n", printable(name), cell(v))
	return nil
}

// table prints a list of objects, one column per member name.
func table(w io.Writer, name string, list []jsontext.Value) error {
	rows := make([]map[string]jsontext.Value, len(list))
	columns := map[string]bool{}
	for i, e := range list {
		if err := json.Unmarshal(e, &rows[i]); err != nil {
			return err
		}
		for k := range rows[i] {
			columns[k] = true
		}
	}
	names := slices.Sorted(maps.Keys(columns))
	say(w, "%s:\n", printable(name))
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	header := make([]string, len(names))
	for i, k := range names {
		header[i] = printable(k)
	}
	say(tw, "  %s\n", strings.Join(header, "\t"))
	for _, row := range rows {
		cells := make([]string, len(names))
		for i, k := range names {
			cells[i] = "-"
			if v, ok := row[k]; ok {
				cells[i] = cell(v)
			}
		}
		say(tw, "  %s\n", strings.Join(cells, "\t"))
	}
	return tw.Flush()
}

// cell is a value as text: a string without its quotes, anything else as JSON.
func cell(v jsontext.Value) string {
	var s string
	if v.Kind() != '"' || json.Unmarshal(v, &s) != nil {
		s = string(v)
	}
	return printable(s)
}

// explained renders the answer of models explain in the layout of kick-off
// section 3.2: one block per target, a blank line between blocks. Text from
// the server is printable() like every rendered value; --json has the exact
// bytes of each body.
func explained(w io.Writer, answer []byte) error {
	var v struct {
		Targets []struct {
			Target  string `json:"target"`
			Skipped *struct {
				Code  string `json:"code"`
				Param string `json:"param"`
			} `json:"skipped"`
			Effort *struct {
				Requested *string `json:"requested"`
				Alias     *string `json:"alias"`
				Sent      *string `json:"sent"`
				Source    string  `json:"source"`
				Adjusted  bool    `json:"adjusted"`
			} `json:"effort"`
			MaxOutput *struct {
				Requested *int64 `json:"requested"`
				Alias     *int64 `json:"alias"`
				Sent      *int64 `json:"sent"`
			} `json:"max_output"`
			Changes string      `json:"changes"`
			URL     string      `json:"url"`
			Header  http.Header `json:"header"`
			Body    string      `json:"body"`
		} `json:"targets"`
	}
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	line := func(name, value string) { say(w, "%-12s%s\n", name, value) }
	for i, b := range v.Targets {
		if i > 0 {
			say(w, "\n")
		}
		line("target", printable(b.Target))
		switch e, m := b.Effort, b.MaxOutput; {
		case b.Skipped != nil:
			line("skipped", strings.TrimSpace(printable(b.Skipped.Code)+" "+printable(b.Skipped.Param)))
		case e != nil && m != nil:
			adjusted := ""
			if e.Adjusted {
				adjusted = " · adjusted"
			}
			line("effort", fmt.Sprintf("requested=%s · alias=%s · sent=%s · source=%s%s", layer(e.Requested), layer(e.Alias), layer(e.Sent), printable(e.Source), adjusted))
			line("max output", fmt.Sprintf("requested=%s · alias=%s · sent=%s", layer(m.Requested), layer(m.Alias), layer(m.Sent)))
			line("changes", cmp.Or(printable(b.Changes), "-"))
			line("url", printable(b.URL))
			for _, k := range slices.Sorted(maps.Keys(b.Header)) {
				for _, h := range b.Header[k] {
					line("header", printable(k+": "+h))
				}
			}
			line("body", printable(b.Body))
		}
	}
	return nil
}

// verified renders the answer of targets verify (RSN-9): one block per call,
// a blank line between blocks, with the level asked, the effort sent, the
// provider's status, the reasoning and output tokens, the error and the
// provider's own text when there are, and the exact body sent; then verified
// or failed, and whether the result was stored. Text from the server is
// printable() like every rendered value; --json has the exact bytes of each
// body.
func verified(w io.Writer, answer []byte) error {
	var v struct {
		Target string `json:"target"`
		OK     bool   `json:"ok"`
		Stored bool   `json:"stored"`
		Calls  []struct {
			Effort          string                `json:"effort"`
			EffortSent      *string               `json:"effort_sent"`
			Status          int                   `json:"status"`
			ReasoningTokens *int64                `json:"reasoning_tokens"`
			OutputTokens    int64                 `json:"output_tokens"`
			Body            string                `json:"body"`
			Error           *domain.Error         `json:"error"`
			ProviderMessage string                `json:"provider_message"`
			ProviderError   *domain.ProviderCause `json:"provider_error"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	line := func(name, value string) { say(w, "%-12s%s\n", name, value) }
	for _, c := range v.Calls {
		line("effort", cmp.Or(printable(c.Effort), "- (no reasoning control)"))
		line("sent", layer(c.EffortSent))
		status := "-" // no answer: refused before the provider, or cut
		if c.Status != 0 {
			status = strconv.Itoa(c.Status)
		}
		line("status", status)
		line("reasoning", layer(c.ReasoningTokens))
		line("output", strconv.FormatInt(c.OutputTokens, 10))
		if c.Error != nil {
			line("error", printable(c.Error.Code+": "+c.Error.Message))
		}
		if p := c.ProviderError; p != nil {
			var parts []string
			for _, f := range [][2]string{{"type", p.Type}, {"code", p.Code}, {"param", p.Param}} {
				if f[1] != "" {
					parts = append(parts, f[0]+"="+f[1])
				}
			}
			line("cause", printable(strings.Join(parts, " ")))
		}
		if c.ProviderMessage != "" {
			line("provider", printable(c.ProviderMessage))
		}
		line("body", printable(c.Body))
		say(w, "\n")
	}
	switch {
	case v.OK && v.Stored:
		say(w, "verified: %s, the result is stored\n", printable(v.Target))
	case v.OK:
		say(w, "verified: %s, but the target changed during the run, so the result is not stored\n", printable(v.Target))
	default:
		say(w, "failed: %s, not every call answered 2xx\n", printable(v.Target))
	}
	return nil
}

// layer is one recorded value of a layer, "-" when absent.
func layer[T string | int64](v *T) string {
	if v == nil {
		return "-"
	}
	return printable(fmt.Sprint(*v))
}

// usageShown renders the answer of usage show as a table per window, the
// previous one after a blank line: a line naming the window's span and its
// source, then a header and a row per group: the billing mode, the grouped
// columns, the sums, the counts and the percentiles; "-" for a value that
// does not apply or is unknown, such as the cost of a subscription (USE-7)
// or a count the daily sums do not hold.
func usageShown(w io.Writer, answer []byte) error {
	type window struct {
		Source   string                      `json:"source"`
		Since    string                      `json:"since"`
		Until    string                      `json:"until"`
		Groups   []map[string]jsontext.Value `json:"groups"`
		Previous *window                     `json:"previous"`
	}
	var v window
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	from := map[string]string{"records": "from the records",
		"daily": "from the daily sums, whole UTC days: no estimated, unpriced, length, empty or percentiles"}
	for i, win := range []*window{&v, v.Previous} {
		if win == nil {
			break
		}
		title := "window"
		if i == 1 {
			title = "\nprevious window"
		}
		say(w, "%s %s to %s, %s\n", title, printable(win.Since), printable(win.Until), cmp.Or(from[win.Source], printable(win.Source)))
		if len(win.Groups) == 0 {
			say(w, "no usage in the window\n")
			continue
		}
		columns := []string{"billing"}
		for _, c := range []string{"key", "model", "target", "effort_sent"} {
			if slices.ContainsFunc(win.Groups, func(g map[string]jsontext.Value) bool { _, ok := g[c]; return ok }) {
				columns = append(columns, c)
			}
		}
		columns = append(columns, "requests", "errors", "input_tokens", "cache_read_tokens", "cache_write_tokens", "output_tokens",
			"reasoning_tokens", "estimated", "cost_usd", "unpriced", "length", "empty",
			"output_tokens_p50", "output_tokens_p90", "reasoning_tokens_p50", "reasoning_tokens_p90")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		header := make([]string, len(columns))
		for i, c := range columns {
			header[i] = strings.Replace(c, "_tokens", "", 1)
		}
		say(tw, "%s\n", strings.Join(header, "\t"))
		for _, g := range win.Groups {
			cells := make([]string, len(columns))
			for i, c := range columns {
				cells[i] = "-"
				if value, ok := g[c]; ok {
					cells[i] = cell(value)
				}
			}
			say(tw, "%s\n", strings.Join(cells, "\t"))
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return nil
}

// tested renders the answer of telemetry test as the line of kick-off section
// 3.2, as far as the test got: each step it passed, then the one that failed
// with the cause (TEL-2).
func tested(w io.Writer, answer []byte) error {
	var v struct {
		Outcome string `json:"outcome"`
		Status  int    `json:"status"`
		Message string `json:"message"`
		TraceID string `json:"trace_id"`
	}
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	steps := []string{"credentials: resolved", "reachable: yes", "authorized: yes"}
	switch v.Outcome {
	case "credential_unresolved":
		steps = []string{"credentials: unresolved"}
	case "unreachable":
		steps = append(steps[:1], "reachable: no")
	case "unauthorized":
		steps = append(steps[:2], fmt.Sprintf("authorized: no (%d)", v.Status))
	case "not_found":
		steps = append(steps[:2], fmt.Sprintf("span: not_found (%d)", v.Status))
	default:
		steps = append(steps, fmt.Sprintf("span: %s (%d)", printable(v.Outcome), v.Status))
	}
	if v.TraceID != "" {
		steps = append(steps, "trace_id="+printable(v.TraceID))
	}
	if v.Message != "" {
		steps = append(steps, printable(v.Message))
	}
	say(w, "%s\n", strings.Join(steps, " · "))
	return nil
}

// quotaShown renders the answer of usage quota: its note, then a header and a
// row per window, the providers' own before the keys' shares; "-" for a value
// absent from the answer, such as the key of a provider's own window or the
// retry of a window not exhausted.
func quotaShown(w io.Writer, answer []byte) error {
	var v struct {
		Note    string                      `json:"note"`
		Windows []map[string]jsontext.Value `json:"windows"`
	}
	if err := json.Unmarshal(answer, &v); err != nil {
		return err
	}
	say(w, "quota windows: %s\n", printable(v.Note))
	if len(v.Windows) == 0 {
		say(w, "no quota window is declared\n")
		return nil
	}
	columns := []string{"provider", "key", "share", "window", "unit", "used", "limit", "used_pct", "retry_after_s"}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	say(tw, "%s\n", strings.Join(columns, "\t"))
	for _, win := range v.Windows {
		cells := make([]string, len(columns))
		for i, c := range columns {
			cells[i] = "-"
			if value, ok := win[c]; ok {
				cells[i] = cell(value)
			}
		}
		say(tw, "%s\n", strings.Join(cells, "\t"))
	}
	return tw.Flush()
}
