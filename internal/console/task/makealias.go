package task

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/rules"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

// makeSteps is Make an alias's step table.
func makeSteps() []ui.Step {
	return []ui.Step{{ID: "name", Title: "name"}, {ID: "model", Title: "model"}, {ID: "fallbacks", Title: "fallbacks"},
		{ID: "settings", Title: "settings"}, {ID: "check", Title: "check"}, {ID: "make", Title: "make"}}
}

// MakeAlias makes an alias toward models of the providers added: every
// question is asked, and what the proxy needs settled through a dry run,
// before a target is added; the new targets are checked through the paid
// step before the alias is made. An alias that exists is kept; with
// --fallback it gets the fallbacks it lacks.
func MakeAlias(ctx context.Context, u *ui.UI, px *proxy.Proxy, h *host.Host) (string, error) {
	r := &run{u: u, px: px, h: h}
	res, err := r.makeAlias(ctx)
	return res, r.kept(ctx, err)
}

func (r *run) makeAlias(ctx context.Context) (string, error) {
	if err := ready(ctx, r.u, r.h, "name"); err != nil {
		return "", err
	}
	n, err := r.u.Text(ctx, ui.Question{ID: "alias", Flag: "alias", Step: "name", Prompt: "a name for the alias your clients call",
		Default: "main", HasDefault: true, Check: nonEmpty})
	if err != nil {
		return "", err
	}
	if err := r.listModels(ctx); err != nil {
		return "", err
	}
	if m, ok := r.model(n); ok {
		return r.exists(ctx, m)
	}
	if err := r.listProviders(ctx); err != nil {
		return "", err
	}
	p, err := r.pickProvider(ctx, ui.Question{ID: "provider", Flag: "provider", Step: "model", Prompt: "Which provider has the model?"}, true)
	if err != nil {
		return "", err
	}
	model, err := r.pickModel(ctx, ui.Question{ID: "model", Flag: "model", Step: "model"}, p)
	if err != nil {
		return "", err
	}
	fallbacks, err := r.pickFallbacks(ctx, "fallbacks")
	if err != nil {
		return "", err
	}
	effort, err := r.u.Text(ctx, ui.Question{ID: "effort", Flag: "effort", Step: "settings",
		Prompt: "a default reasoning effort, such as low, medium or high; empty for none", HasDefault: true})
	if err != nil {
		return "", err
	}
	limit := ui.Question{ID: "max-output-tokens", Flag: "max-output-tokens", Step: "settings", Prompt: "the alias's output cap in tokens", Check: positive}
	var c string
	if r.u.Given(limit) {
		if c, err = r.u.Text(ctx, limit); err != nil {
			return "", err
		}
	}
	if err := r.listTargets(ctx); err != nil {
		return "", err
	}
	a := r.newPlan(n, proxy.AliasDecl{}, append([]string{p.Name + "/" + model}, fallbacks...))
	if c != "" {
		a.setCap(c)
	}
	if effort != "" {
		a.setEffort(effort)
	}
	if err := r.settle(ctx, "settings", &a); err != nil {
		return "", err
	}
	toward := strings.Join(a.targets, ", ")
	checked, err := r.check(ctx, "check", inAll, a.targets)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w; no alias or key was created%s", err, r.unadd(ctx, a, err))
	case !checked:
		r.sayKept(ctx)
		return "Not checked: alias " + n + " was not made.", nil
	}
	say(ctx, r.u, "adding alias "+n+" toward "+toward)
	var change proxy.Change
	if err := r.px.Call(ctx, &change, "models add", a.flags(), n); err != nil {
		return "", err
	}
	r.made = append(r.made, "alias "+n+" added")
	r.warn(ctx, change.Findings, true, a.resources()...)
	if a.effort != "" {
		if err := r.explain(ctx, n); err != nil {
			return "", err
		}
	}
	return "Done: alias " + n + " toward " + toward + ".", nil
}

// exists keeps alias m, which exists; with --fallback, the fallbacks it
// lacks are added to it, so a run again with the same flags is kept; with
// --reverify and no fallback to add, its targets are checked again through
// the paid step. At a terminal without either, an alias with fewer than
// three targets is offered a fallback picked from a provider's models
// (phase-8 design section 3.2).
func (r *run) exists(ctx context.Context, m proxy.Model) (string, error) {
	toward := "alias " + m.Name + " exists, toward " + strings.Join(m.Targets, ", ") + "; kept"
	kept := toward + ": ./setup.sh cli models set " + rules.ShellWord(m.Name) + " changes it"
	var adds []string
	if q := (ui.Question{ID: "fallback", Flag: "fallback", Step: "fallbacks"}); r.u.Given(q) {
		given, err := r.u.Text(ctx, q)
		if err != nil {
			return "", err
		}
		adds = r.fresh(ctx, m, strings.Split(given, ","))
	}
	switch {
	case len(adds) == 0 && r.u.Given(ui.Question{ID: "reverify"}):
		return r.checkAgain(ctx, m, toward, kept)
	case len(adds) == 0 && r.u.Asks() && !r.u.Given(ui.Question{ID: "fallback"}) && len(m.Targets) < 3:
		add, err := r.u.Confirm(ctx, ui.Question{ID: "add-fallback", Step: "fallbacks", Prompt: toward + ". Add a fallback to it?", Default: "yes"})
		if err != nil || !add {
			return kept, err
		}
		return r.addFallback(ctx, m)
	case len(adds) == 0:
		return kept, nil
	}
	if err := r.listProviders(ctx); err != nil {
		return "", err
	}
	if _, err := r.pickFallbacks(ctx, "fallbacks"); err != nil { // refuses a fallback of a provider not added
		return "", err
	}
	return r.extend(ctx, m.Name, adds)
}

// fresh is adds without the targets alias m already has, each said kept.
func (r *run) fresh(ctx context.Context, m proxy.Model, adds []string) []string {
	var out []string
	for _, t := range adds {
		if slices.Contains(m.Targets, t) {
			say(ctx, r.u, t+" is already a target of "+m.Name+"; kept")
		} else {
			out = append(out, t)
		}
	}
	return out
}

// checkAgain checks alias m's targets again through the paid step: the
// providers first, so the check reads their credentials and timeouts.
func (r *run) checkAgain(ctx context.Context, m proxy.Model, toward, kept string) (string, error) {
	if err := r.listProviders(ctx); err != nil {
		return "", err
	}
	if err := r.listTargets(ctx); err != nil {
		return "", err
	}
	checked, err := r.check(ctx, "check", inAll, m.Targets)
	switch {
	case err != nil:
		return "", err
	case !checked:
		return kept, nil
	}
	return toward + ", and checked again", nil
}

// addFallback adds a fallback to alias m, of a provider already added.
func (r *run) addFallback(ctx context.Context, m proxy.Model) (string, error) {
	if err := r.listProviders(ctx); err != nil {
		return "", err
	}
	p, err := r.pickProvider(ctx, ui.Question{ID: "fallback-provider", Step: "fallbacks", Prompt: "A fallback for " + m.Name + ": from which provider?"}, false)
	if err != nil {
		return "", err
	}
	model, err := r.pickModel(ctx, ui.Question{ID: "fallback-model", Step: "fallbacks"}, p)
	if err != nil {
		return "", err
	}
	return r.extend(ctx, m.Name, []string{p.Name + "/" + model})
}

// extend appends adds to alias n, settles what the proxy needs, checks the
// targets through the paid step, then sets the alias's targets and, when it
// has an effort, says what it sends. The alias's own declaration rides whole
// in the dry run, so its budget, effort and cap judge the new targets. Shared
// with MakeAlias; it reads alias n from the models listed, so listModels
// comes first.
func (r *run) extend(ctx context.Context, n string, adds []string) (string, error) {
	m, ok := r.model(n)
	if !ok {
		return "", fmt.Errorf("alias %s is not listed", n)
	}
	if adds = r.fresh(ctx, m, adds); len(adds) == 0 {
		return "alias " + n + " already toward " + strings.Join(m.Targets, ", ") + "; kept", nil
	}
	var decl proxy.AliasDecl
	if err := r.px.Call(ctx, &decl, "models show", nil, n); err != nil {
		return "", err
	}
	if err := r.listTargets(ctx); err != nil {
		return "", err
	}
	a := r.newPlan(n, decl, append(slices.Clone(m.Targets), adds...))
	if err := r.settle(ctx, "settings", &a); err != nil {
		return "", err
	}
	checked, err := r.check(ctx, "check", inAll, a.targets)
	switch {
	case err != nil:
		return "", fmt.Errorf("%w; alias %s was not changed%s", err, n, r.unadd(ctx, a, err))
	case !checked:
		r.sayKept(ctx)
		return "Not checked: alias " + n + " was not changed.", nil
	}
	res, err := r.setAlias(ctx, a, true)
	if err != nil || m.Reasoning.Effort == "" && a.effort == "" {
		return res, err
	}
	// The alias has an effort: what it now sends to each target is said, and
	// its new targets are said kept should that read fail (both callers say
	// r.made on an error).
	r.made = append(r.made, "alias "+n+" toward "+strings.Join(a.targets, ", "))
	if err := r.explain(ctx, n); err != nil {
		return "", err
	}
	return res, nil
}

// setAlias says alias a's new targets, sets them, and the cap and effort
// the run asked, and says the findings on it; checked when its targets'
// check has passed.
func (r *run) setAlias(ctx context.Context, a aliasPlan, checked bool) (string, error) {
	toward := strings.Join(a.targets, ", ")
	say(ctx, r.u, "alias "+a.name+" now toward "+toward)
	if err := r.setModel(ctx, a, checked, a.flags()...); err != nil {
		return "", err
	}
	return "Done: alias " + a.name + " toward " + toward + ".", nil
}

// setModel runs models set on alias a with flags and says the findings on
// a and its targets.
func (r *run) setModel(ctx context.Context, a aliasPlan, checked bool, flags ...string) error {
	var change proxy.Change
	if err := r.px.Call(ctx, &change, "models set", flags, a.name); err != nil {
		return err
	}
	r.warn(ctx, change.Findings, checked, a.resources()...)
	return nil
}
