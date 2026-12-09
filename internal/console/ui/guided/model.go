// Package guided is the console's front at a terminal: a Bubble Tea root
// model that draws the question a session goroutine asks, and a bridge of
// messages between the two (docs/design/phase-7.md section 5). The model
// only draws and answers; the work stays on the session goroutine.
package guided

import (
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/jorlaru/stargaite/internal/console/piece"
	"github.com/jorlaru/stargaite/internal/console/ui"
)

// releaseWait is how long lines said after an answer are held, so the frame
// without the answered question (after a reveal, the one that leaves the
// alternate screen) is drawn before they are printed: Bubble
// Tea prints a line at once, on whichever screen was drawn last (research:
// RB section 0.6), and draws a frame at most 1/60 s after it changes.
const releaseWait = 100 * time.Millisecond

// frameWait is the hold after any other answer: two frames, room for the
// one without the question to be drawn.
const frameWait = 2 * time.Second / 60

// Messages from the bridge.
type (
	result struct {
		text string
		err  error
	}
	askMsg struct {
		q     ui.Question
		reply chan<- result // buffered (1): the model never blocks on it
	}
	cancelMsg struct{ reply chan<- result }
	sayMsg    struct {
		text string
		done chan struct{} // closed once the line is printed
	}
	doneMsg    struct{}
	releaseMsg struct{}
	tickMsg    struct{ reply chan<- result } // a second of the work asked with reply
)

// Model is the root model: the step bar and the asked piece, under the
// title said once at start.
type Model struct {
	version       string
	width, height int
	ask           *askMsg     // the question asked, nil while the session works
	piece         piece.Piece // its piece
	holding       bool        // a reveal is shown, or a question just ended: lines wait
	held          []sayMsg
	interrupted   bool
	quitting      bool // the program ends: its last frame is drawn empty
}

// NewModel returns the root model, titled with the console's version.
func NewModel(version string) Model {
	return Model{version: ui.OneLine(version), width: 80, height: 24}
}

// Interrupted reports whether Ctrl-C was pressed.
func (m Model) Interrupted() bool { return m.interrupted }

// Init implements tea.Model. The title is said once, above the first frame,
// so no frame starts on the screen's first row, where an erase scrolls the
// whole screen into tmux's or screen's history (research: RC section 3.2).
func (m Model) Init() tea.Cmd { return tea.Println("StargAIte console " + m.version) }

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case askMsg:
		m.ask = &msg
		m.piece = newPiece(msg.q)
		switch msg.q.Kind {
		case ui.KindReveal:
			m.holding = true
		case ui.KindWork:
			return m, tick(msg.reply)
		}
	case tickMsg:
		if m.ask != nil && m.ask.reply == msg.reply {
			return m, tick(msg.reply)
		}
	case cancelMsg:
		if m.ask != nil && m.ask.reply == msg.reply {
			return m.answered()
		}
	case sayMsg:
		if m.holding {
			m.held = append(m.held, msg)
			return m, nil
		}
		return m, printLine(msg)
	case releaseMsg:
		if _, revealing := m.piece.(*reveal); revealing {
			return m, nil // a new reveal began: its end releases them
		}
		cmds := make([]tea.Cmd, len(m.held))
		for i, s := range m.held {
			cmds[i] = printLine(s)
		}
		m.holding, m.held = false, nil
		return m, tea.Sequence(cmds...)
	case doneMsg:
		m.quitting = true
		return m, tea.Quit
	case tea.KeyPressMsg:
		if m.piece == nil {
			if msg.String() == "ctrl+c" {
				m.interrupted, m.quitting = true, true
				return m, tea.Quit
			}
			return m, nil
		}
		return m.update(msg)
	case tea.PasteMsg:
		if m.piece != nil {
			return m.update(msg)
		}
	}
	return m, nil
}

// update hands msg to the piece and replies when it answers. Ctrl-C quits
// the program as well as answering ui.ErrQuit.
func (m Model) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	p, a := m.piece.Update(msg)
	m.piece = p
	if a == nil {
		return m, nil
	}
	m.ask.reply <- result{text: a.Value, err: a.Err}
	if errors.Is(a.Err, ui.ErrQuit) {
		m.interrupted, m.quitting = true, true
		m.ask, m.piece = nil, nil
		return m, tea.Quit
	}
	return m.answered()
}

// answered clears the question and holds the lines said next until the
// frame without it has been drawn: a line printed above a frame as tall as
// the room left would scroll that frame's first rows into the history, and
// after a reveal it would land on the alternate screen.
func (m Model) answered() (tea.Model, tea.Cmd) {
	wait := frameWait
	if _, revealed := m.piece.(*reveal); revealed {
		wait = releaseWait
	}
	m.ask, m.piece, m.holding = nil, nil, true
	return m, tea.Tick(wait, func(time.Time) tea.Msg { return releaseMsg{} })
}

// tick redraws the work asked with reply in a second.
func tick(reply chan<- result) tea.Cmd {
	return tea.Tick(time.Second, func(time.Time) tea.Msg { return tickMsg{reply} })
}

// printLine prints a said line above the frame, then tells the bridge, so the
// session's next message comes after it.
func printLine(s sayMsg) tea.Cmd {
	return tea.Sequence(tea.Println(s.text), func() tea.Msg { close(s.done); return nil })
}

// newPiece is the piece that asks q.
func newPiece(q ui.Question) piece.Piece {
	switch q.Kind {
	case ui.KindText:
		return piece.Text(q)
	case ui.KindConfirm:
		return piece.Confirm(q)
	case ui.KindReveal:
		return &reveal{q: q, created: time.Now()}
	case ui.KindPickMany:
		return piece.PickMany(q)
	case ui.KindSecret:
		return piece.Secret(q)
	case ui.KindWork:
		return piece.Work(q)
	case ui.KindPaid:
		return piece.Paid(q)
	}
	return piece.Pick(q)
}

// View implements tea.Model. The content always ends with "\n", so the last
// line stays when the program exits (research: RB section 0.5); once the
// program ends it is empty, and Bubble Tea's final flush erases the frame,
// so no "working…" stays under the said lines.
func (m Model) View() tea.View {
	if m.quitting {
		return tea.View{}
	}
	var lines []string
	if b := m.ask; b != nil && b.q.Bar.Current >= 0 {
		if b.q.Bar.Task != "" {
			lines = append(lines, ansi.Truncate(piece.Strong(b.q.Bar.Task)+piece.Dim(fmt.Sprintf("  step %d of %d", b.q.Bar.Current+1, len(b.q.Bar.Titles))), m.width, "…"))
		}
		lines = append(lines, stepBar(b.q.Bar, m.width))
	}
	lines = append(lines, "")
	var v tea.View
	if m.piece == nil {
		lines = append(lines, "working…")
	} else {
		// The frame, with the empty row its final "\n" makes, stays one row
		// less than the screen, so growing never brings its first row to the
		// screen's first row.
		used, room := len(lines), m.height-len(lines)-2
		lines = append(lines, m.piece.View(m.width, room))
		if c, ok := m.piece.(piece.Cursorer); ok {
			x, y := c.Cursor(m.width, room)
			v.Cursor = tea.NewCursor(x, y+used)
		}
		_, v.AltScreen = m.piece.(*reveal)
	}
	v.SetContent(strings.Join(lines, "\n") + "\n")
	return v
}

// stepBar is "✓ done → ● current → pending" in width cells, done green,
// current bold cyan, pending dim: the done steps lose their titles first,
// then the bar is cut.
func stepBar(b ui.Bar, width int) string {
	join := func(short bool) string {
		parts := make([]string, len(b.Titles))
		for i, t := range b.Titles {
			switch {
			case i < b.Current && short:
				parts[i] = piece.Green("✓")
			case i < b.Current:
				parts[i] = piece.Green("✓ " + t)
			case i == b.Current:
				parts[i] = piece.Strong("● " + t)
			default:
				parts[i] = piece.Dim(t)
			}
		}
		return strings.Join(parts, piece.Dim(" → "))
	}
	s := join(false)
	if ansi.StringWidth(s) > width {
		s = join(true)
	}
	return ansi.Truncate(s, width, "…")
}
