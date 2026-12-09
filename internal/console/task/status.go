package task

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/rules"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

// ErrNotSetUp is Status's answer, as the default view (the preset
// "default"), when nothing is set up: no container, or no provider, alias or
// key (phase-8 design section 4). Nothing was said; main starts the first run.
var ErrNotSetUp = errors.New("not set up")

// Status says what exists, what needs attention, each with the command that
// fixes it, and what to do next, then ends (phase-8 design section 4). It
// reads, and calls nothing paid. With check, it first fetches the clone's
// upstream and says whether it has an upgrade.
func Status(ctx context.Context, u *ui.UI, px *proxy.Proxy, h *host.Host) (string, error) {
	byDefault := u.Given(ui.Question{ID: "default"})
	if u.Given(ui.Question{ID: "check", Flag: "check"}) {
		if err := sayUpgrade(ctx, u, h); err != nil {
			return "", err
		}
	}
	p, err := h.Plane()
	if err != nil {
		return "", err
	}
	clone := h.CloneVersion(ctx)
	runs, err := h.ContainerRuns(ctx)
	exists := runs
	if err == nil && !runs {
		exists, err = h.ContainerExists(ctx)
	}
	head := func(proxyVersion, state string) string {
		return strings.Join([]string{strings.TrimSpace("StargAIte " + proxyVersion), state, p.BaseURL, "console " + h.Console}, " · ")
	}
	switch {
	case err != nil:
		return "", err
	case !exists && byDefault:
		return "", ErrNotSetUp
	case !exists:
		return "", sayLines(ctx, u, ui.RoleActivity, head("", "not installed"), "", "Next", next([]rules.Suggestion{{Command: "./setup.sh install", Words: "the first run"}}))
	case !runs:
		return "", sayLines(ctx, u, ui.RoleWarn, head("", "stopped"), "", "Next", next([]rules.Suggestion{{Command: "./setup.sh start", Words: "start it"},
			{Command: "./setup.sh logs", Words: "its last log lines"}}))
	case h.Ready(ctx) != nil:
		return "", sayLines(ctx, u, ui.RoleError, head("", "not ready"), "", "Next", next([]rules.Suggestion{{Command: "./setup.sh logs", Words: "its last log lines"},
			{Command: "./setup.sh restart", Words: "restart it"}}))
	}
	var (
		export   proxy.ExportReply
		validate proxy.Change
		version  proxy.VersionReply
	)
	if err := readAll(ctx, px, read{"export", &export}, read{"validate", &validate}, read{"version", &version}); err != nil {
		lines := []string{head(version.Version, "running")}
		if up := rules.Upgrades(rules.Facts{Running: version.Version, Clone: clone, Release: h.Release != ""}); len(up) > 0 {
			lines = append(lines, "", "Next", next(up))
		}
		_ = sayLines(ctx, u, ui.RoleGood, lines...)
		return "", err
	}
	f := facts(export, validate)
	f.Running, f.Clone, f.Release = version.Version, clone, h.Release != ""
	f.Upstream, f.Ahead, _ = h.Ahead(ctx)
	if byDefault && (f.Providers == 0 || len(f.Aliases) == 0 || f.Keys == 0) {
		return "", ErrNotSetUp
	}
	lines := append([]string{head(version.Version, "running"), ""}, exist(export)...)
	if a := attention(export, validate.Findings); len(a) > 0 {
		lines = append(append(lines, "", "Needs attention"), a...)
	}
	return "", sayLines(ctx, u, ui.RoleGood, append(lines, "", "Next", next(rules.Suggest(f)))...)
}

// sayLines says each line; one holding newlines is said line by line. The
// first, the head, is in role head, coloured by the state at a terminal; a
// row of Needs attention is a warning (phase-8 design section 4).
func sayLines(ctx context.Context, u *ui.UI, head ui.Role, lines ...string) error {
	for i, l := range lines {
		for _, one := range strings.Split(l, "\n") {
			role := ui.RoleActivity
			switch {
			case i == 0:
				role = head
			case strings.HasPrefix(one, "  ! "):
				role = ui.RoleWarn
			}
			if err := u.SayAs(ctx, role, one); err != nil {
				return err
			}
		}
	}
	return nil
}

// exist is the status's rows of what exists.
func exist(e proxy.ExportReply) []string {
	row := func(label string, values []string) []string {
		if len(values) == 0 {
			values = []string{"none"}
		}
		out := []string{fmt.Sprintf("  %-10s %s", label, values[0])}
		for _, v := range values[1:] {
			out = append(out, fmt.Sprintf("  %-10s %s", "", v))
		}
		return out
	}
	var aliases, keys, budgets []string
	if b := e.Settings.Budget; b != nil {
		budgets = append(budgets, "instance "+usd(b))
	}
	for _, n := range slices.Sorted(maps.Keys(e.Models)) {
		m := e.Models[n]
		aliases = append(aliases, n+" → "+strings.Join(m.Targets, ", then "))
		if m.Budget != nil {
			budgets = append(budgets, "alias "+n+" "+usd(m.Budget))
		}
	}
	for _, n := range slices.Sorted(maps.Keys(e.Keys)) {
		k := e.Keys[n]
		line := n + " (" + mayCall(k.Models) + ")"
		if k.RPMLimit > 0 {
			line += " · " + strconv.FormatInt(k.RPMLimit, 10) + " rpm"
		}
		keys = append(keys, line)
		if k.Budget != nil {
			budgets = append(budgets, "key "+n+" "+usd(k.Budget))
		}
	}
	traces := "off"
	if t := e.Settings.Telemetry; t != nil && t.OTLPEndpoint != "" {
		traces = t.OTLPEndpoint
	}
	var providers []string
	if len(e.Providers) > 0 {
		providers = []string{strings.Join(slices.Sorted(maps.Keys(e.Providers)), ", ")}
	}
	out := row("Providers", providers)
	out = append(out, row("Aliases", aliases)...)
	out = append(out, row("Keys", keys)...)
	out = append(out, row("Budgets", budgets)...)
	return append(out, row("Traces", []string{traces})...)
}

// attention is the status's Needs attention: each finding of validate in
// plain words with the command that fixes it, a paid one saying its calls;
// then each provider no alias reaches, with how to remove it, and each
// other target in no alias.
func attention(e proxy.ExportReply, findings []proxy.Finding) []string {
	var out []string
	add := func(line string, commands ...string) {
		out = append(out, "  ! "+line)
		for _, c := range commands {
			out = append(out, "      "+c)
		}
	}
	for _, f := range findings {
		line := rules.Plain(f.Code, f.Resource, f.Message)
		if id, ok := strings.CutPrefix(f.Resource, "targets/"); ok && f.Code == "target_unverified" {
			line += " (" + strconv.Itoa(calls(proxy.Target{Reasoning: e.Targets[id].Reasoning})) + " paid call(s))"
		}
		if c := rules.Command(f.Code, f.Resource, f.Message); c != "" {
			add(line, c)
		} else {
			add(line)
		}
	}
	inAlias := func(id string) bool {
		for _, m := range e.Models {
			if slices.Contains(m.Targets, id) {
				return true
			}
		}
		return false
	}
	targets := slices.Sorted(maps.Keys(e.Targets))
	orphan := map[string]bool{}
	for _, p := range slices.Sorted(maps.Keys(e.Providers)) {
		var own []string
		for _, id := range targets {
			if strings.HasPrefix(id, p+"/") {
				own = append(own, id)
			}
		}
		if slices.ContainsFunc(own, inAlias) {
			continue
		}
		var recipe []string
		for _, id := range own {
			orphan[id] = true
			recipe = append(recipe, "./setup.sh cli targets remove "+rules.ShellWord(id)+" --yes")
		}
		recipe = append(recipe, "./setup.sh cli providers remove "+rules.ShellWord(p)+" --yes")
		if v := e.Providers[p].APIKeyEnv; v != "" && !sharedKey(e, p, v) {
			recipe = append(recipe, "./setup.sh secret "+rules.ShellWord(v)+" --unset")
		}
		add("provider "+p+" is in no alias: ./setup.sh alias makes one toward it, or this removes it", recipe...)
	}
	for _, id := range targets {
		if !orphan[id] && !inAlias(id) {
			add("target "+id+" is in no alias", "./setup.sh cli targets remove "+rules.ShellWord(id)+" --yes")
		}
	}
	return out
}

// next is the status's Next rows: each command, then what it does.
func next(s []rules.Suggestion) string {
	width := 0
	for _, x := range s {
		width = max(width, min(len(x.Command), 40))
	}
	var b strings.Builder
	for i, x := range s {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "  %-*s  %s", width, x.Command, x.Words)
	}
	return b.String()
}

// sayUpgrade fetches the clone's upstream and says whether it has commits
// the clone lacks; at a release, how to move to a newer one.
func sayUpgrade(ctx context.Context, u *ui.UI, h *host.Host) error {
	if h.Release != "" {
		return u.Say(ctx, "upgrade: this clone is at release "+h.CloneVersion(ctx)+"; "+newerRelease)
	}
	upstream, ahead, err := h.Fetch(ctx)
	if err != nil {
		return err
	}
	if ahead > 0 {
		return u.Say(ctx, "upgrade: "+strconv.Itoa(ahead)+" new commit(s) on "+upstream+"; ./setup.sh upgrade applies them")
	}
	return u.Say(ctx, "upgrade: none, up to date with "+upstream)
}

// mayCall is the aliases a key may call: "*" is every alias, and none is
// no alias.
func mayCall(models []string) string {
	switch {
	case len(models) == 0:
		return "no alias"
	case len(models) == 1 && models[0] == "*":
		return "every alias"
	}
	return strings.Join(models, ", ")
}

// usd is "<limit> USD", then ", resets <interval>" when there is one.
func usd(b *proxy.Budget) string {
	s := strconv.FormatFloat(b.LimitUSD, 'f', -1, 64) + " USD"
	if b.ResetInterval != "" {
		s += ", resets " + b.ResetInterval
	}
	return s
}

// sharedKey reports whether a provider other than p names variable v.
func sharedKey(e proxy.ExportReply, p, v string) bool {
	for name, other := range e.Providers {
		if name != p && other.APIKeyEnv == v {
			return true
		}
	}
	return false
}
