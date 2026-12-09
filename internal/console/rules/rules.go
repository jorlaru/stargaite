// Package rules holds the console's two tables. Warnings: for each code
// internal/config can warn with, the step of the running task that resolves
// it, so the warning is held until then, the plain words that say it, and
// the command the status prints for it (phase-8 design section 4).
// Suggestions: what the status suggests next (suggest.go).
package rules

import (
	"fmt"
	"regexp"
	"strings"
)

// Warning is one row of the table.
type Warning struct {
	Code  string
	Held  string // the step of the running task that resolves it: "recreate" or "check"; "status": only the status says it; "" is shown at once
	Words string // plain words, %s is the resource's name; "" shows the CLI's own message
}

// Warnings is the table, a fresh slice on each call: one row per code
// internal/config can warn with.
func Warnings() []Warning {
	return []Warning{
		{"credential_unresolved", "recreate", "%s: its key is not in the container yet"},
		{"url_unresolved", "", "%s: its host name did not resolve from the container; the proxy tries again on each call, so check the URL if this lasts"},
		{"target_unverified", "check", "%s is not checked yet"},
		{"unpriced", "", "%s has no prices, so no budget counts its spend"},
		{"no_fallback_prices", "", "%s has no prices: its cost is the provider's own report, and a call without one counts nothing"},
		{"reasoning_undeclared", "status", "%s: its reasoning levels are not declared, so an effort is sent as given and never in the off form"},
		{"effort_dropped", "", "%s: the alias's effort is not sent toward a target whose reasoning dialect is none"},
		{"endpoint_unservable", "", ""},
		{"unknown_alias", "", "%s names an alias that does not exist: its calls to that alias get an error"},
		{"unknown_provider", "", ""},
		{"quota_beyond_retention", "", ""},
		{"env_file_unreadable", "", ""},
		{"env_file_malformed", "", ""},
		{"env_file_quoted", "", ""},
	}
}

// Lookup returns the row of code.
func Lookup(code string) (Warning, bool) {
	for _, w := range Warnings() {
		if w.Code == code {
			return w, true
		}
	}
	return Warning{}, false
}

// Plain says a warning about the resource name: the row's words, or else the
// resource and the CLI's own message. The resource is named in words, such
// as "target a" for targets/a.
func Plain(code, name, message string) string {
	name = Named(name)
	if w, ok := Lookup(code); ok && w.Words != "" {
		return fmt.Sprintf(w.Words, name)
	}
	return name + ": " + message
}

// Command is the command the status prints for a finding of code on
// resource, whose message is message, with names in it as shell words; ""
// when no command fixes it (phase-8 design section 4).
func Command(code, resource, message string) string {
	kind, name, _ := strings.Cut(resource, "/")
	name = ShellWord(name)
	switch kind + " " + code {
	case "providers credential_unresolved":
		return "./setup.sh provider --provider " + name + " --replace"
	case "settings credential_unresolved":
		variable, _, _ := strings.Cut(message, " ")
		return "./setup.sh secret " + ShellWord(variable)
	case "targets target_unverified":
		return "./setup.sh cli targets verify " + name + " --max-output-tokens 64"
	case "targets reasoning_undeclared":
		return "./setup.sh cli targets set " + name + " --level <level> --can-disable=<true|false>, one --level per level it takes"
	case "targets unpriced", "targets no_fallback_prices":
		return "./setup.sh cli targets set " + name + " --pricing input_per_million=<usd>,output_per_million=<usd>,as_of=<YYYY-MM-DD>"
	case "keys unknown_alias":
		return "./setup.sh cli keys set " + name + " --model <alias>, one --model per alias it may call"
	case "models effort_dropped", "models endpoint_unservable":
		return "./setup.sh cli models explain " + name
	}
	return ""
}

// ShellWord is s as it is when a shell reads it so, else single-quoted: a
// target's id comes from a provider's model list and may hold ; $ or a
// quote, a file name a space.
func ShellWord(s string) string {
	if regexp.MustCompile(`^[A-Za-z0-9._:/@+=-]+$`).MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Named turns a resource of internal/config, such as targets/a, into words;
// a resource of another form, such as settings, is kept as it is.
func Named(res string) string {
	kinds := map[string]string{"providers": "provider", "targets": "target", "models": "alias", "keys": "key"}
	if kind, name, ok := strings.Cut(res, "/"); ok && kinds[kind] != "" {
		return kinds[kind] + " " + name
	}
	return res
}
