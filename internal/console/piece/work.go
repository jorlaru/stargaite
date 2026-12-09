package piece

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

// work is shown while a step runs, with the seconds it has taken and no
// animation: Esc stops it, Ctrl-C quits. The root model redraws it each
// second.
type work struct {
	q     ui.Question
	start time.Time
	now   func() time.Time
}

// Work shows q.Prompt while the session works.
func Work(q ui.Question) Piece { return workAt(q, time.Now) }

// workAt is Work on the clock now.
func workAt(q ui.Question, now func() time.Time) Piece { return work{q: q, start: now(), now: now} }

func (w work) Update(msg tea.Msg) (Piece, *Answer) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "esc":
			if w.q.Back { // during a replay
				return w, &Answer{Err: ui.ErrBack}
			}
			return w, &Answer{Err: ui.ErrLeave}
		case "ctrl+c":
			return w, &Answer{Err: ui.ErrQuit}
		}
	}
	return w, nil // a paste included
}

func (w work) View(width, height int) string {
	took := Dim(fmt.Sprintf(" %ds", int(w.now().Sub(w.start).Seconds())))
	esc := "stop"
	if w.q.Back {
		esc = "back"
	}
	return fit([]string{w.q.Prompt + "…" + took, keys("esc", esc, "ctrl+c", "quit")}, width, height, 0)
}
