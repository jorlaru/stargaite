package task

import (
	"bufio"
	"context"
	"errors"
	"io"
	"regexp"
	"strings"

	"github.com/jorlaru/stargaite/internal/console/host"
	"github.com/jorlaru/stargaite/internal/console/proxy"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

// secretSteps is Set secrets's step table.
func secretSteps() []ui.Step {
	return []ui.Step{{ID: "values", Title: "values"}, {ID: "recreate", Title: "recreate"}}
}

// SetSecrets writes the variables named, or with --unset removes them, in
// .env, then recreates the container once, when it exists, so the proxy
// reads them (phase-8 design section 3.1). Each value is typed hidden at a
// terminal, or read from standard input, one line per variable, without
// one; never from an argument, and never said. A name that is not a
// variable's, or that the console owns (STARGAITE_*), is refused before
// anything is asked.
func SetSecrets(ctx context.Context, u *ui.UI, _ *proxy.Proxy, h *host.Host) (string, error) {
	names, err := secretNames(ctx, u)
	if err != nil {
		return "", err
	}
	unset := u.Given(ui.Question{ID: "unset", Flag: "unset"})
	values := map[string]string{}
	in := bufio.NewReader(u.Input())
	for _, n := range names {
		if unset {
			break
		}
		if u.Asks() {
			values[n], err = u.Secret(ctx, ui.Question{ID: "value", Item: n, Step: "values", Prompt: n})
		} else {
			values[n], err = readValue(in, n)
		}
		if err != nil {
			return "", err
		}
	}
	// A stopped container stays stopped: start reads the variables.
	exists, runs, err := container(ctx, h)
	if err != nil {
		return "", err
	}
	var changed []string
	for _, n := range names {
		var removed bool
		if unset {
			removed, err = h.EnvUnset(n)
		} else {
			removed, err = true, h.EnvSet(n, values[n])
		}
		if err != nil {
			return "", err
		}
		if removed {
			changed = append(changed, n)
		}
	}
	what := strings.Join(changed, ", ") + " written to .env"
	if unset {
		what = strings.Join(changed, ", ") + " removed from .env"
	}
	if len(changed) == 0 {
		return "None of " + strings.Join(names, ", ") + " is in .env; nothing was changed.", nil
	}
	switch {
	case !exists:
		return "Done: " + what + "; no container exists yet, and ./setup.sh install creates it with them.", nil
	case !runs:
		return "Done: " + what + "; the container is stopped, and ./setup.sh start reads them.", nil
	}
	if err := recreate(ctx, u, h, "recreate", true); err != nil {
		return "", err
	}
	return "Done: " + what + ", and the container recreated.", nil
}

// namesOnly refuses an argument that is not a variable's name without
// saying it: `secret A_KEY sk-…` must not print the key.
const namesOnly = "give variable names only (letters, digits, _): each value is typed hidden, or read from standard input"

// secretNames is the names given as arguments, each a variable's name the
// console does not own.
func secretNames(ctx context.Context, u *ui.UI) ([]string, error) {
	if !u.Given(ui.Question{ID: "names"}) {
		return nil, &ui.UsageError{Msg: "missing the variables: ./setup.sh secret <VAR>… [--unset]"}
	}
	given, err := u.Text(ctx, ui.Question{ID: "names", Step: "values"})
	if err != nil {
		return nil, err
	}
	names := strings.Split(given, ",")
	for _, n := range names {
		switch {
		case !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(n): // never said back: it may be a value
			return nil, &ui.UsageError{Msg: namesOnly}
		case strings.HasPrefix(n, "STARGAITE_"):
			return nil, &ui.UsageError{Msg: n + " belongs to the console: ./setup.sh install and remote set it"}
		}
	}
	return names, nil
}

// readValue reads the value of name, one line of in; the error never holds
// what was read.
func readValue(in *bufio.Reader, name string) (string, error) {
	line, err := in.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", errors.New("no value of " + name + " on standard input: pipe one line per variable, or run it at a terminal")
	}
	v := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
	return v, ui.Storable(name, v)
}
