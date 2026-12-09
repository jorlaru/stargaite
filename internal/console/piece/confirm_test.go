package piece

import (
	"errors"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

func applyQuestion(def string) ui.Question {
	return ui.Question{ID: "apply", Step: "apply", Prompt: "Apply?", Kind: ui.KindConfirm,
		Options: []ui.Option{{Value: "yes", Label: "Yes"}, {Value: "no", Label: "No"}}, Default: def}
}

func TestConfirmDefaultNo(t *testing.T) {
	p := Confirm(applyQuestion(""))
	v := read(p.View(80, 24))
	if !strings.Contains(v, "› No") || !strings.Contains(v, "  Yes") ||
		!strings.HasSuffix(v, "↑↓ move  enter pick  esc leave  ctrl+c quit") {
		t.Fatalf("view:\n%s", v)
	}
	_, a := send(t, p, keyEnter)
	if a == nil || a.Value != "no" {
		t.Fatalf("answer %+v; want no", a)
	}
	_, a = send(t, Confirm(applyQuestion("")), keyUp, keyEnter)
	if a == nil || a.Value != "yes" {
		t.Fatalf("up, enter: %+v; want yes", a)
	}
}

func TestConfirmDefaultYes(t *testing.T) {
	_, a := send(t, Confirm(applyQuestion("yes")), keyEnter)
	if a == nil || a.Value != "yes" {
		t.Fatalf("answer %+v; want yes", a)
	}
	_, a = send(t, Confirm(applyQuestion("yes")), keyDown, keyDown, keyEnter)
	if a == nil || a.Value != "no" {
		t.Fatalf("down, enter: %+v; want no", a)
	}
}

func TestConfirmIgnoresPaste(t *testing.T) {
	p := Confirm(applyQuestion(""))
	before := read(p.View(80, 24))
	p, a := send(t, p, tea.PasteMsg{Content: "yes\n"}, typed("y")[0], keyCtrlV)
	if a != nil || read(p.View(80, 24)) != before {
		t.Fatalf("paste or typing changed the confirm: %+v\n%s", a, read(p.View(80, 24)))
	}
}

func TestConfirmEscAndCtrlC(t *testing.T) {
	_, a := send(t, Confirm(applyQuestion("")), keyEsc)
	if a == nil || !errors.Is(a.Err, ui.ErrLeave) {
		t.Fatalf("esc: %+v", a)
	}
	_, a = send(t, Confirm(applyQuestion("")), keyCtrlC)
	if a == nil || !errors.Is(a.Err, ui.ErrQuit) {
		t.Fatalf("ctrl+c: %+v", a)
	}
	v := read(Confirm(applyQuestion("")).View(80, 2))
	fits(t, v, 80, 2)
	if !strings.Contains(v, "› No") {
		t.Fatalf("at height 2 the cursor row is hidden:\n%s", v)
	}
}

// TestConfirmBarAndEnds: the selected answer is the bar the whole width;
// Home is Yes and End is No.
func TestConfirmBarAndEnds(t *testing.T) {
	q := ui.Question{ID: "yes", Step: "s", Prompt: "continue?"}
	if v := Confirm(q).View(20, 10); !strings.Contains(v, "\n  Yes\n\x1b[1;7;36m› No"+strings.Repeat(" ", 16)+"\x1b[m\n") {
		t.Errorf("view %q", v)
	}
	if _, a := send(t, Confirm(q), tea.KeyPressMsg{Code: tea.KeyHome}, keyEnter); a == nil || a.Value != "yes" {
		t.Errorf("home: %+v", a)
	}
	if _, a := send(t, Confirm(q), tea.KeyPressMsg{Code: tea.KeyHome}, tea.KeyPressMsg{Code: tea.KeyEnd}, keyEnter); a == nil || a.Value != "no" {
		t.Errorf("end: %+v", a)
	}
}
