package guided

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

// through is s as the program writes it under profile p: ANSI at a
// terminal, ASCII under NO_COLOR.
func through(t *testing.T, p colorprofile.Profile, s string) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := (&colorprofile.Writer{Forward: &b, Profile: p}).Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// TestStyles: each role of phase-8 design section 5.1 in its style, and
// under NO_COLOR what stays of it: bold, faint and reverse, no colour.
func TestStyles(t *testing.T) {
	q := ui.Question{ID: "model", Step: "model", Prompt: "Which model?", Kind: ui.KindPick,
		Options: []ui.Option{{Value: "x", Label: "x"}, {Value: "y", Label: "y"}},
		Bar:     ui.Bar{Task: "Make an alias", Titles: []string{"name", "model", "check"}, Current: 1}}
	m, _ := NewModel("v").Update(askMsg{q: q, reply: make(chan result, 1)})
	frame := m.(Model).View().Content
	for _, c := range []struct{ role, colour, ascii string }{
		{"task", "\x1b[1;36mMake an alias\x1b[m\x1b[2m  step 2 of 3\x1b[m", "\x1b[1mMake an alias\x1b[m\x1b[2m  step 2 of 3\x1b[m"},
		{"done step", "\x1b[32m✓ name\x1b[m", "✓ name"},
		{"current step", "\x1b[1;36m● model\x1b[m", "\x1b[1m● model\x1b[m"},
		{"pending step", "\x1b[2mcheck\x1b[m", "\x1b[2mcheck\x1b[m"},
		{"selected row", "\x1b[1;7;36m› x" + strings.Repeat(" ", 77) + "\x1b[m", "\x1b[1;7m› x"},
		{"other row", "\n  y\n", "\n  y\n"},
		{"keys line", "\x1b[36m↑↓\x1b[m \x1b[2mmove\x1b[m  \x1b[36menter\x1b[m \x1b[2mpick\x1b[m", "↑↓\x1b[m \x1b[2mmove\x1b[m"},
	} {
		if !strings.Contains(frame, c.colour) {
			t.Errorf("%s: %q not in the frame:\n%q", c.role, c.colour, frame)
		}
		if got := through(t, colorprofile.ASCII, frame); !strings.Contains(got, c.ascii) || strings.Contains(got, "36m") {
			t.Errorf("%s under NO_COLOR: %q not in\n%q", c.role, c.ascii, got)
		}
	}
	for _, c := range []struct {
		role ui.Role
		want string
	}{
		{ui.RoleActivity, "\x1b[2m│ a\x1b[m\n\x1b[2m│ b\x1b[m"},
		{ui.RoleWarn, "\x1b[33m│ a\x1b[m\n\x1b[33m│ b\x1b[m"},
		{ui.RoleError, "\x1b[31m│ a\x1b[m\n\x1b[31m│ b\x1b[m"},
		{ui.RoleGood, "\x1b[32m│ a\x1b[m\n\x1b[32m│ b\x1b[m"},
		{ui.RoleOutput, "a\nb"},
	} {
		if got := styled(c.role, "a\nb"); got != c.want {
			t.Errorf("role %d: %q, want %q", c.role, got, c.want)
		}
	}
	if got := recorded(ui.Question{Prompt: "a name"}, "main"); got != "\x1b[32m✓\x1b[m \x1b[2ma name\x1b[m main" {
		t.Errorf("record %q", got)
	}
	if got := through(t, colorprofile.ASCII, styled(ui.RoleWarn, "a")); ansi.Strip(got) != "│ a" || strings.Contains(got, "33") {
		t.Errorf("a warning under NO_COLOR: %q", got)
	}
}

// TestWorkTicks: the work piece is redrawn each second while it is asked,
// and a tick of a work no longer asked starts no other.
func TestWorkTicks(t *testing.T) {
	reply := make(chan result, 1)
	m, cmd := NewModel("v").Update(askMsg{q: ui.Question{ID: "up", Step: "s", Prompt: "restarting", Kind: ui.KindWork}, reply: reply})
	if cmd == nil {
		t.Fatal("no tick for the work")
	}
	if _, cmd = m.Update(tickMsg{reply}); cmd == nil {
		t.Error("the tick of the work asked starts no next one")
	}
	if _, cmd = m.Update(tickMsg{make(chan result, 1)}); cmd != nil {
		t.Error("a tick of another work starts one")
	}
}

// TestHistoryUnderNoColor: what is printed above the frame, past the
// program's colour profile, takes the profile too: under NO_COLOR a kept
// answer and a warning reach the terminal with no colour.
func TestHistoryUnderNoColor(t *testing.T) {
	h := start(t) // NO_COLOR, as the program's ASCII profile
	u := ui.New(h.front, nil)
	done := make(chan error, 1)
	go func() {
		_, err := u.Pick(h.ctx, ui.Question{ID: "a", Prompt: "Which?", Options: []ui.Option{{Value: "x", Label: "x"}}})
		if err == nil {
			err = u.SayAs(h.ctx, ui.RoleWarn, "careful")
		}
		done <- err
	}()
	h.waitShown("Which?")
	h.enter()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the pick never ended")
	}
	out := h.waitOutput("careful")
	if regexp.MustCompile(`\x1b\[(\d+;)*3[0-7]m`).MatchString(out) || !strings.Contains(ansi.Strip(out), "✓ Which? x") {
		t.Errorf("output %q", out)
	}
}
