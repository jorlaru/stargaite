package piece

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

func workQuestion() ui.Question {
	return ui.Question{ID: "up", Step: "recreate", Prompt: "restarting", Kind: ui.KindWork}
}

func TestWorkKeys(t *testing.T) {
	if v := read(Work(workQuestion()).View(80, 20)); v != "restarting… 0s\nesc stop  ctrl+c quit" {
		t.Fatalf("view %q", v)
	}
	if _, a := send(t, Work(workQuestion()), keyEsc); a == nil || !errors.Is(a.Err, ui.ErrLeave) {
		t.Fatalf("esc: %+v", a)
	}
	if _, a := send(t, Work(workQuestion()), keyCtrlC); a == nil || !errors.Is(a.Err, ui.ErrQuit) {
		t.Fatalf("ctrl+c: %+v", a)
	}
	if _, a := send(t, Work(workQuestion()), typed("a")[0], keyEnter, tea.PasteMsg{Content: "x"}); a != nil {
		t.Fatalf("answered %+v", *a)
	}
}

// TestWorkSeconds: the work shows the whole seconds it has taken.
func TestWorkSeconds(t *testing.T) {
	now := time.Unix(100, 0)
	w := workAt(workQuestion(), func() time.Time { return now })
	now = now.Add(2500 * time.Millisecond)
	if v := read(w.View(80, 20)); !strings.HasPrefix(v, "restarting… 2s\n") {
		t.Errorf("view %q", v)
	}
}

// TestWorkBackKeys: during a replay Esc goes back, and the keys line says so.
func TestWorkBackKeys(t *testing.T) {
	q := workQuestion()
	q.Back = true
	if v := read(Work(q).View(80, 20)); !strings.HasSuffix(v, "esc back  ctrl+c quit") {
		t.Errorf("view %q", v)
	}
	if _, a := send(t, Work(q), keyEsc); a == nil || !errors.Is(a.Err, ui.ErrBack) {
		t.Errorf("esc: %+v; want ErrBack", a)
	}
}
