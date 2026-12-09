package task

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jorlaru/stargaite/internal/console/ui"
	"github.com/jorlaru/stargaite/internal/console/ui/plain"
)

// secret runs Set secrets with the plain front, answers and in as its
// standard input; it returns the result and the output.
func (m *machineWorld) secret(answers map[string]string, in string) (string, string, error) {
	var out bytes.Buffer
	u := ui.New(plain.New(&out), answers).WithInput(strings.NewReader(in))
	res, err := u.Run(context.Background(), secretSteps(), func(ctx context.Context) (string, error) {
		return SetSecrets(ctx, u, nil, m.h)
	})
	return res, out.String(), err
}

func TestSecretFromInput(t *testing.T) {
	p := closedPort(t)
	m := machineClone(t, psRuns, psRuns, "")
	m.serveOnUp(p)
	m.env("STARGAITE_PORT=" + p + "\nB_KEY='old'\n")
	res, out, err := m.secret(map[string]string{"names": "A_KEY,B_KEY"}, "first value\nsecond\r\n")
	if err != nil || res != "Done: A_KEY, B_KEY written to .env, and the container recreated." {
		t.Fatalf("res %q, err %v\n%s", res, err, out)
	}
	if got := m.envFile(); got != "STARGAITE_PORT="+p+"\nB_KEY='second'\nA_KEY='first value'\n" {
		t.Errorf(".env %q", got)
	}
	if m.ups("--no-build") != 1 || m.ups("--build") != 0 {
		t.Errorf("docker %q", m.dockerLog())
	}
	if strings.Contains(out, "first value") || strings.Contains(out, "second") {
		t.Errorf("a value was said:\n%s", out)
	}
}

func TestSecretNoContainer(t *testing.T) {
	m := machineClone(t, psNone, psNone, "")
	res, _, err := m.secret(map[string]string{"names": "A_KEY"}, "v\n")
	if err != nil || res != "Done: A_KEY written to .env; no container exists yet, and ./setup.sh install creates it with them." {
		t.Fatalf("res %q, err %v", res, err)
	}
	if m.envFile() != "A_KEY='v'\n" || strings.Contains(m.dockerLog(), "compose up") {
		t.Errorf(".env %q, docker %q", m.envFile(), m.dockerLog())
	}
}

func TestSecretUnset(t *testing.T) {
	m := machineClone(t, psNone, psNone, "")
	m.env("A_KEY='v'\nOTHER=1\n")
	res, _, err := m.secret(map[string]string{"names": "A_KEY", "unset": "yes"}, "")
	if err != nil || res != "Done: A_KEY removed from .env; no container exists yet, and ./setup.sh install creates it with them." {
		t.Fatalf("res %q, err %v", res, err)
	}
	if m.envFile() != "OTHER=1\n" {
		t.Errorf(".env %q", m.envFile())
	}
	res, _, err = m.secret(map[string]string{"names": "A_KEY", "unset": "yes"}, "")
	if err != nil || res != "None of A_KEY is in .env; nothing was changed." {
		t.Fatalf("again: res %q, err %v", res, err)
	}
}

// A stopped container stays stopped; an unset on a running one recreates it.
func TestSecretContainerState(t *testing.T) {
	m := machineClone(t, psNone, psRuns, "")
	res, _, err := m.secret(map[string]string{"names": "A_KEY"}, "v\n")
	if err != nil || res != "Done: A_KEY written to .env; the container is stopped, and ./setup.sh start reads them." {
		t.Fatalf("stopped: res %q, err %v", res, err)
	}
	if strings.Contains(m.dockerLog(), "compose up") {
		t.Errorf("a stopped container was started: %q", m.dockerLog())
	}
	p := closedPort(t)
	m = machineClone(t, psRuns, psRuns, "")
	m.serveOnUp(p)
	m.env("STARGAITE_PORT=" + p + "\nA_KEY='v'\n")
	res, _, err = m.secret(map[string]string{"names": "A_KEY", "unset": "yes"}, "")
	if err != nil || res != "Done: A_KEY removed from .env, and the container recreated." || m.ups("--no-build") != 1 {
		t.Fatalf("unset: res %q, err %v, docker %q", res, err, m.dockerLog())
	}
}

func TestSecretRefused(t *testing.T) {
	m := machineClone(t, psRuns, psRuns, "")
	m.env("A_KEY='kept'\n")
	for _, c := range []struct{ names, msg string }{
		{"", "missing the variables: ./setup.sh secret <VAR>… [--unset]"},
		{"A_KEY,bad-name", "give variable names only (letters, digits, _): each value is typed hidden, or read from standard input"},
		{"A_KEY,sk-typed-value", "give variable names only (letters, digits, _): each value is typed hidden, or read from standard input"},
		{"STARGAITE_PORT", "STARGAITE_PORT belongs to the console: ./setup.sh install and remote set it"},
		{"A_KEY=sk-typed-value", "give variable names only (letters, digits, _): each value is typed hidden, or read from standard input"},
	} {
		answers := map[string]string{}
		if c.names != "" {
			answers["names"] = c.names
		}
		_, _, err := m.secret(answers, "x\n")
		var usage *ui.UsageError
		if !errors.As(err, &usage) || err.Error() != c.msg {
			t.Errorf("%q: err %v, want %q", c.names, err, c.msg)
		}
	}
	// Input that ends early writes nothing, and the error holds no value.
	_, _, err := m.secret(map[string]string{"names": "A_KEY,B_KEY"}, "secret-one\n")
	if err == nil || err.Error() != "no value of B_KEY on standard input: pipe one line per variable, or run it at a terminal" {
		t.Errorf("short input: %v", err)
	}
	if m.envFile() != "A_KEY='kept'\n" || strings.Contains(m.dockerLog(), "compose up") {
		t.Errorf(".env %q, docker %q", m.envFile(), m.dockerLog())
	}
}
