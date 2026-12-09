package task

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/rules"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

const (
	// another is the pick's option for a service that is no preset.
	another = "+another"
	// recreates ends the first change the reader agrees to, as setup.sh's
	// agree says it.
	recreates = ", and the container is then recreated to read it: requests in flight are given time to finish, and the rate-limit windows restart"
)

// addSteps is Add providers' step table.
func addSteps() []ui.Step {
	return []ui.Step{{ID: "which", Title: "which"}, {ID: "add", Title: "add"}, {ID: "key", Title: "key"},
		{ID: "write", Title: "write"}, {ID: "recreate", Title: "recreate"}}
}

// keyCheckPath is where a key is checked for free, after the base URL, or ""
// for the model list. OpenRouter's model list answers without a key, so a
// key for OpenRouter's host, whatever the provider is named, is checked at
// /key, which states the key's limits.
func keyCheckPath(baseURL string) string {
	if u, err := url.Parse(baseURL); err == nil && strings.EqualFold(u.Hostname(), "openrouter.ai") {
		return "/key"
	}
	return ""
}

// picked is one provider of the run: as listed or as added, its findings,
// and what became of its key, in the result's words (never the key).
type picked struct {
	name     string
	res      proxy.Provider
	added    bool
	findings []proxy.Finding
	outcome  string
	add      []string // the flags of its providers add, still to run; nil once listed
}

// adding is one run of Add providers.
type adding struct {
	u       *ui.UI
	px      *proxy.Proxy
	h       *host.Host
	presets []proxy.Preset
	listed  []proxy.Provider
	agreed  bool // the reader agreed to the recreate: set by confirm only
}

// envWrite is a key for .env and the provider it was asked for.
type envWrite struct{ name, value, by string }

// AddProviders adds the providers the reader picks, and their keys. Every
// question is answered, and each key checked with one free call, before
// anything is written: so a usage error or a No leaves every file as it
// was. Then the keys go to .env, the override gets the line a service on
// the host needs, and the container is recreated once to read them.
func AddProviders(ctx context.Context, u *ui.UI, px *proxy.Proxy, h *host.Host) (string, error) {
	r := &adding{u: u, px: px, h: h}
	if err := r.start(ctx); err != nil {
		return "", err
	}
	names, err := r.pick(ctx)
	if err != nil {
		return "", err
	}
	var chosen []*picked
	var writes []envWrite // the keys for .env, written once every question is answered
	for _, n := range names {
		p, err := r.provider(ctx, n)
		if err != nil {
			return "", err
		}
		var w *envWrite
		if p.outcome, w, err = r.key(ctx, p, writes); err != nil {
			return "", err
		}
		if w != nil {
			writes = append(writes, *w)
		}
		chosen = append(chosen, p)
	}
	wrote, err := r.write(ctx, chosen, writes)
	if err != nil {
		return "", err
	}
	unread, err := r.unread(chosen)
	if err != nil {
		return "", err
	}
	if err := r.recreate(ctx, unread, wrote); err != nil {
		return "", err
	}
	if err := r.resolves(ctx, chosen); err != nil {
		return "", err
	}
	for _, p := range chosen {
		r.warn(ctx, p.findings)
	}
	parts := make([]string, len(chosen))
	for i, p := range chosen {
		verb := " kept, "
		if p.added {
			verb = " added, "
		}
		parts[i] = p.name + verb + p.outcome
	}
	return "Done: " + strings.Join(parts, "; ") + ".", nil
}

// start checks the container runs and is ready, and reads the presets and
// the providers.
func (r *adding) start(ctx context.Context) error {
	if err := ready(ctx, r.u, r.h, "which"); err != nil {
		return err
	}
	var presets proxy.PresetsReply
	var listed proxy.ProvidersReply
	if err := r.px.Call(ctx, &presets, "providers presets", nil); err != nil {
		return err
	}
	if err := r.px.Call(ctx, &listed, "providers list", nil); err != nil {
		return err
	}
	r.presets, r.listed = presets.Presets, listed.Providers
	return nil
}

// pick asks for the providers: presets, providers already added, or one new
// service. A flag that answers one provider is refused with several, and so
// is a new service among several from the flags.
func (r *adding) pick(ctx context.Context) ([]string, error) {
	q := ui.Question{ID: "provider", Flag: "provider", Step: "which", Prompt: "Which providers do you want to add?", Other: another}
	for _, p := range r.presets {
		label := p.Name
		if p.Untested {
			label += ", untested"
		}
		if p.BaseURL == "" {
			label += ", asks for its URL"
		}
		if _, ok := r.listedAs(p.Name); ok {
			label += "  ✓ added"
		}
		q.Options = append(q.Options, ui.Option{Value: p.Name, Label: label})
	}
	for _, p := range r.listed {
		if _, ok := r.presetAs(p.Name); !ok {
			q.Options = append(q.Options, ui.Option{Value: p.Name, Label: p.Name + "  ✓ added"})
		}
	}
	q.Options = append(q.Options, ui.Option{Value: another, Label: "another OpenAI- or Anthropic-compatible service"})
	names, err := r.u.PickMany(ctx, q)
	if err != nil {
		return nil, err
	}
	names = distinct(names)
	if len(names) > 1 {
		for _, f := range []string{"base-url", "protocol", "api-key-env", "allow-private-network"} {
			if r.u.Given(ui.Question{ID: f}) {
				return nil, &ui.UsageError{Msg: fmt.Sprintf("--%s answers one provider: add %s one at a time", f, strings.Join(names, ", "))}
			}
		}
		for _, n := range names {
			_, listed := r.listedAs(n)
			if _, preset := r.presetAs(n); r.u.Given(q) && !listed && !preset {
				return nil, &ui.UsageError{Msg: "--provider: several providers at once are presets or providers already added; add " + n + " on its own"}
			}
		}
	}
	if i := slices.Index(names, another); i >= 0 {
		if names[i], err = r.u.Text(ctx, ui.Question{ID: "provider-name", Flag: "provider", Step: "add", Prompt: "a name for the service"}); err != nil {
			return nil, err
		}
	}
	return distinct(names), nil
}

// distinct is names without repeats, in the order first given: a provider
// named twice is added once.
func distinct(names []string) []string {
	var out []string
	for _, n := range names {
		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// provider is n as listed, or as it will be added, from its preset or as
// another compatible service, with the questions each asks.
func (r *adding) provider(ctx context.Context, n string) (*picked, error) {
	if p, ok := r.listedAs(n); ok {
		say(ctx, r.u, "provider "+n+" exists; kept")
		return &picked{name: n, res: p}, nil
	}
	res, flags, err := r.describe(ctx, n)
	if err != nil {
		return nil, err
	}
	res.Name = n
	res.BaseURL, res.AllowPrivateNetwork, err = r.reach(ctx, n, res.BaseURL, " (Ollama binds 127.0.0.1 unless OLLAMA_HOST=0.0.0.0)")
	if err != nil {
		return nil, err
	}
	if res.AllowPrivateNetwork {
		flags = append(flags, "--allow-private-network")
	}
	return &picked{name: n, res: res, add: append([]string{"--base-url", res.BaseURL}, flags...)}, nil
}

// add runs p's providers add, when it has one, and takes the provider as
// published and its findings.
func (r *adding) add(ctx context.Context, p *picked) error {
	if p.add == nil {
		return nil
	}
	say(ctx, r.u, "adding provider "+p.name)
	var change proxy.ProviderChange
	if err := r.px.Call(ctx, &change, "providers add", p.add, p.name); err != nil {
		return err
	}
	p.res, p.added, p.add = change.Resource, true, nil
	for _, f := range change.Findings {
		if f.Resource == "providers/"+p.name {
			p.findings = append(p.findings, f)
		}
	}
	return nil
}

// describe is n as it will be declared, protocol, base URL and credential
// variable, and the flags that declare it: a preset's own URL unless it has
// none or the flags give one; for another service, all three asked.
func (r *adding) describe(ctx context.Context, n string) (proxy.Provider, []string, error) {
	urlQ := ui.Question{ID: "base-url", Flag: "base-url", Step: "add", Prompt: "its base URL",
		Check: userinfo("the base URL", "its key is asked hidden")}
	if p, ok := r.presetAs(n); ok {
		res := proxy.Provider{Protocol: p.Protocol, BaseURL: p.BaseURL, APIKeyEnv: p.APIKeyEnv}
		if p.BaseURL != "" && !r.u.Given(urlQ) {
			return res, nil, nil
		}
		urlQ.Prompt = "the base URL of " + n
		var err error
		res.BaseURL, err = r.u.Text(ctx, urlQ)
		return res, nil, err
	}
	say(ctx, r.u, n+" is not a preset: another OpenAI- or Anthropic-compatible service")
	protocol, err := r.u.Pick(ctx, ui.Question{ID: "protocol", Flag: "protocol", Step: "add", Prompt: "its protocol",
		Options: []ui.Option{{Value: "openai", Label: "openai"}, {Value: "anthropic", Label: "anthropic"}}, Default: "openai", HasDefault: true})
	if err != nil {
		return proxy.Provider{}, nil, err
	}
	url, err := r.u.Text(ctx, urlQ)
	if err != nil {
		return proxy.Provider{}, nil, err
	}
	variable, err := r.u.Text(ctx, ui.Question{ID: "api-key-env", Flag: "api-key-env", Step: "add",
		Prompt: "the variable for its credential, or none", Default: variableOf(n, "_API_KEY"), HasDefault: true})
	res := proxy.Provider{Protocol: protocol, BaseURL: url}
	if err != nil {
		return res, nil, err
	}
	if variable == "none" {
		return res, []string{"--protocol", protocol, "--billing", "none"}, nil
	}
	res.APIKeyEnv = variable
	return res, []string{"--api-key-env", variable, "--protocol", protocol, "--billing", "pay_per_use"}, nil
}

// variableOf is n as setup.sh names a variable after it: upper-cased, every
// rune outside [A-Z0-9_] "_", then suffix, such as a new service's _API_KEY.
func variableOf(n, suffix string) string {
	return strings.Map(func(c rune) rune {
		if (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
			return c
		}
		return '_'
	}, strings.ToUpper(n)) + suffix
}

// reach is url as the container reaches it, and whether n must allow
// private networks: a URL on the host's loopback moves to the host's bridge
// address, which is private, said with hint; for plain HTTP the reader is
// asked.
func (r *adding) reach(ctx context.Context, n, url, hint string) (string, bool, error) {
	if moved, ok := host.ToContainer(url); ok {
		say(ctx, r.u, "localhost inside the container is the container: "+n+" is reached at "+moved+
			", the host's bridge address, so it must listen beyond the host's loopback"+hint)
		return moved, true, nil
	}
	q := ui.Question{ID: "allow-private-network", Flag: "allow-private-network", Step: "add",
		Prompt: url + " is plain HTTP or a private address: allow it?", Default: "no", HasDefault: true}
	if !strings.HasPrefix(url, "http://") && !r.u.Given(q) {
		return url, false, nil
	}
	allow, err := r.u.Confirm(ctx, q)
	return url, allow, err
}

// key is what becomes of p's key, in the result's words, and the write it
// needs, if any: none without a variable; kept when an earlier write of the
// run has it, or when it is in .env and not to be replaced; otherwise asked
// and checked, and returned for the write.
func (r *adding) key(ctx context.Context, p *picked, writes []envWrite) (string, *envWrite, error) {
	v := p.res.APIKeyEnv
	if v == "" {
		return "no key", nil, nil
	}
	if i := slices.IndexFunc(writes, func(w envWrite) bool { return w.name == v }); i >= 0 {
		say(ctx, r.u, v+" is asked once, for "+writes[i].by+": "+p.name+" uses the same key")
		return "key kept in .env", nil, nil
	}
	switch kept, err := r.keep(ctx, v); {
	case err != nil:
		return "", nil, err
	case kept:
		return "key kept in .env", nil, nil
	}
	key, checked, err := checkKey(ctx, r.u, r.h, "key", p.res)
	if err != nil {
		return "", nil, err
	}
	return checked, &envWrite{name: v, value: key, by: p.name}, nil
}

// keep reports whether variable v is in .env and stays: unless the reader,
// or --replace, replaces it.
func (r *adding) keep(ctx context.Context, v string) (bool, error) {
	_, inEnv, err := r.h.EnvGet(v)
	if err != nil || !inEnv {
		return false, err
	}
	replace, err := r.u.Confirm(ctx, ui.Question{ID: "replace", Flag: "replace", Step: "key",
		Prompt: v + " is in .env: replace it?", Default: "no", HasDefault: true})
	if err != nil || replace {
		return false, err
	}
	say(ctx, r.u, v+" is in .env; kept")
	return true, nil
}

// write agrees every change, then makes them, after every question (phase-8
// design section 5.2): the providers not yet added, the keys to .env, then
// the host-gateway line to the override when a provider of chosen is on the
// host's bridge address. It reports whether it wrote to a file.
func (r *adding) write(ctx context.Context, chosen []*picked, writes []envWrite) (bool, error) {
	urls := make([]string, len(chosen))
	for i, p := range chosen {
		urls[i] = p.res.BaseURL
	}
	o, gateway, err := r.gateway(urls)
	if err != nil {
		return false, err
	}
	for _, w := range writes {
		if err := r.agree(ctx, "writing "+w.name+" to .env"); err != nil {
			return false, err
		}
	}
	switch {
	case gateway && o.Exists():
		err = r.consent(ctx, "write", `compose.override.yaml is rewritten with host_gateway=1, keeping its other "# setup:" lines`+recreates)
	case gateway:
		err = r.agree(ctx, "writing compose.override.yaml with host_gateway=1")
	}
	if err != nil {
		return false, err
	}
	for _, p := range chosen {
		if err := r.add(ctx, p); err != nil {
			return false, err
		}
	}
	for _, w := range writes {
		if err := r.h.EnvSet(w.name, w.value); err != nil {
			return false, err
		}
	}
	if gateway {
		o.Set("host_gateway", "1")
		if err := r.h.WriteOverride(o); err != nil {
			return false, err
		}
	}
	return len(writes) > 0 || gateway, nil
}

// gateway reads the override when one of urls is on host.docker.internal,
// and says whether it needs the host-gateway line. An override the reader
// wrote is never rewritten: adding the line is then theirs to do.
func (r *adding) gateway(urls []string) (*host.Override, bool, error) {
	if !slices.ContainsFunc(urls, func(u string) bool { return strings.Contains(u, "//host.docker.internal") }) {
		return nil, false, nil
	}
	o, err := r.h.ReadOverride()
	switch {
	case err != nil:
		return nil, false, err
	case o.Exists() && !o.Marked() && o.Holds("host.docker.internal:host-gateway"):
		return o, false, nil
	case o.Exists() && !o.Marked():
		return nil, false, errors.New(`compose.override.yaml was not written by setup.sh, so it is left as it is: ` +
			`add "host.docker.internal:host-gateway" to the extra_hosts of its stargaite service yourself, or move it away and run this again`)
	}
	return o, o.Get("host_gateway") != "1", nil
}

// unread is the variables of the providers whose key is in .env but not yet
// in the container.
func (r *adding) unread(run []*picked) ([]string, error) {
	var unread []string
	for _, p := range run {
		v := p.res.APIKeyEnv
		if v == "" || p.res.Credential != "unresolved" || slices.Contains(unread, v) {
			continue
		}
		_, inEnv, err := r.h.EnvGet(v)
		if err != nil {
			return nil, err
		}
		if inEnv {
			unread = append(unread, v)
		}
	}
	return unread, nil
}

// recreate recreates the container once, when a file was written or the
// container has yet to read the variables unread, asking first unless the
// reader agreed.
func (r *adding) recreate(ctx context.Context, unread []string, wrote bool) error {
	if !wrote && len(unread) == 0 {
		return nil
	}
	if !r.agreed {
		if err := r.consent(ctx, "recreate", "the container is recreated to read "+strings.Join(unread, ", ")+
			": requests in flight are given time to finish, and the rate-limit windows restart"); err != nil {
			return err
		}
	}
	return recreate(ctx, r.u, r.h, "recreate", wrote)
}

// resolves reads each provider back: its credential must now resolve.
func (r *adding) resolves(ctx context.Context, run []*picked) error {
	for _, p := range run {
		if err := resolved(ctx, r.px, p.name, p.res.APIKeyEnv); err != nil {
			return err
		}
	}
	return nil
}

// warn says findings, but those held until the recreate, by now done; the
// status shows the rest.
func (r *adding) warn(ctx context.Context, findings []proxy.Finding) {
	for _, f := range findings {
		if w, _ := rules.Lookup(f.Code); w.Held != "recreate" && w.Held != "status" {
			sayAs(ctx, r.u, ui.RoleWarn, rules.Plain(f.Code, f.Resource, f.Message))
		}
	}
}

// agree says a change. The first change of the run also says the recreate
// it leads to, and asks to continue.
func (r *adding) agree(ctx context.Context, what string) error {
	if r.agreed {
		say(ctx, r.u, what)
		return nil
	}
	return r.consent(ctx, "write", what+recreates)
}

// consent is confirm, and notes that the reader agreed to the recreate.
func (r *adding) consent(ctx context.Context, step, text string) error {
	if err := confirm(ctx, r.u, step, text); err != nil {
		return err
	}
	r.agreed = true
	return nil
}

func (r *adding) listedAs(n string) (proxy.Provider, bool) {
	return find(r.listed, func(p proxy.Provider) bool { return p.Name == n })
}

func (r *adding) presetAs(n string) (proxy.Preset, bool) {
	return find(r.presets, func(p proxy.Preset) bool { return p.Name == n })
}

// userinfo is the check that refuses a URL, what, with a user or a
// password, never quoting it: its credentials are asked hidden, as asked
// says. Any "@" is refused, so a URL url.Parse misreads (a "/" in the
// password, no scheme) cannot carry one to the screen or an argv.
func userinfo(what, asked string) func(string) error {
	return func(a string) error {
		if strings.Contains(a, "@") {
			return errors.New(what + " must not hold a user or a password: " + asked)
		}
		return nil
	}
}
