package rules

import (
	"fmt"
	"maps"
	"slices"
)

// Facts is what the status and the first run judge.
type Facts struct {
	Providers, Keys int
	Aliases         map[string]int    // alias → how many targets it has
	Unresolved      map[string]string // provider → the variable its credential names, which does not resolve
	Uncapped        bool              // no instance budget is set
	Running, Clone  string            // the proxy's version and the clone's
	Release         bool              // the clone is at a release, whose image is pulled, never built
	Upstream        string            // the clone's upstream
	Ahead           int               // its commits the clone lacks, as last fetched
}

// Suggestion is one row of the status's Next: a command and what it does.
type Suggestion struct{ Command, Words string }

// Suggest is the status's Next, in this order: a fallback for each alias
// with one model, by name; a cap when spend is not capped; Upgrades; then
// what is always there to do.
func Suggest(f Facts) []Suggestion {
	var out []Suggestion
	for _, a := range slices.Sorted(maps.Keys(f.Aliases)) {
		if f.Aliases[a] == 1 {
			out = append(out, Suggestion{"./setup.sh alias --alias " + ShellWord(a), "a fallback for alias " + a + ", which has one model"})
		}
	}
	if f.Uncapped {
		out = append(out, Suggestion{"./setup.sh cli settings set --budget limit_usd=<usd>,reset_interval=monthly", "a cap on what the instance spends"})
	}
	return append(append(out, Upgrades(f)...),
		Suggestion{"./setup.sh alias", "another alias, or a fallback for one"},
		Suggestion{"./setup.sh key", "a key for another app"},
		Suggestion{"./setup.sh cli usage show", "what was spent"},
		Suggestion{"./setup.sh cli --help", "everything else"})
}

// Upgrades is a rebuild when the proxy runs another version than the
// clone's, neither a dev build, or at a release an upgrade to it, then an
// upgrade when the clone's upstream has commits it lacks.
func Upgrades(f Facts) []Suggestion {
	var out []Suggestion
	switch {
	case f.Running == "" || f.Clone == "" || f.Running == f.Clone || f.Running == "dev" || f.Clone == "dev":
	case f.Release:
		out = append(out, Suggestion{"./setup.sh upgrade", "the proxy runs " + f.Running + ", this clone is release " + f.Clone})
	default:
		out = append(out, Suggestion{"./setup.sh upgrade --rebuild", "the proxy runs " + f.Running + ", this clone is " + f.Clone})
	}
	if f.Ahead > 0 {
		out = append(out, Suggestion{"./setup.sh upgrade", fmt.Sprintf("%d new commit(s) on %s", f.Ahead, f.Upstream)})
	}
	return out
}

// Missing is the first run's stages whose own thing is missing, in order
// (phase-7 design section 4.1): "provider" when no provider's credential
// resolves, "alias" when no alias exists, "key" when no key exists.
func Missing(f Facts) []string {
	var out []string
	if f.Providers == len(f.Unresolved) {
		out = append(out, "provider")
	}
	if len(f.Aliases) == 0 {
		out = append(out, "alias")
	}
	if f.Keys == 0 {
		out = append(out, "key")
	}
	return out
}
