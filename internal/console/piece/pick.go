package piece

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

// pick is one of q.Options, filtered by typing, windowed to the height.
type pick struct {
	q      ui.Question
	filter string
	cursor int // index into matches()
}

// Pick asks for one of q.Options.
func Pick(q ui.Question) Piece { return pick{q: q} }

// matches is the options whose group and label hold the filter, ignoring
// case.
func (p pick) matches() []ui.Option {
	f := strings.ToLower(p.filter)
	var out []ui.Option
	for _, o := range p.q.Options {
		if strings.Contains(strings.ToLower(o.Group+" "+o.Label), f) {
			out = append(out, o)
		}
	}
	return out
}

func (p pick) Update(msg tea.Msg) (Piece, *Answer) {
	k, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return p, nil // a paste is never a pick
	}
	if a := leaveOrQuit(p.q, k.String()); a != nil {
		return p, a
	}
	ms := p.matches()
	switch k.String() {
	case "enter":
		if len(ms) > 0 {
			return p, &Answer{Value: ms[p.cursor].Value}
		}
	case "up", "down", "pgup", "pgdown", "home", "end":
		p.cursor = move(k.String(), p.cursor, len(ms))
	case "backspace":
		if r := []rune(p.filter); len(r) > 0 {
			p.filter, p.cursor = string(r[:len(r)-1]), 0
		}
	default:
		if k.Text != "" {
			p.filter, p.cursor = p.filter+k.Text, 0
		}
	}
	return p, nil
}

// page is how far PgUp and PgDn move.
const page = 10

// move is the cursor after key in a list of n rows.
func move(key string, cursor, n int) int {
	switch key {
	case "up":
		cursor--
	case "down":
		cursor++
	case "pgup":
		cursor -= page
	case "pgdown":
		cursor += page
	case "home":
		cursor = 0
	case "end":
		cursor = n - 1
	}
	return max(0, min(n-1, cursor))
}

func (p pick) View(width, height int) string {
	return p.view(width, height, func(o ui.Option) string { return o.Label }, "↑↓", "move", "enter", "pick", "type", "filter")
}

// view draws the prompt, the filter, the window of matches, each as label
// draws it under its group's heading, with how many more are above and
// below, and the keys line.
func (p pick) view(width, height int, label func(ui.Option) string, own ...string) string {
	f := p.filter
	if f == "" {
		f = "type to filter"
	}
	lines := []string{p.q.Prompt, Dim("filter: ") + ui.OneLine(f)}
	ms := p.matches()
	if len(ms) == 0 {
		lines = append(lines, fmt.Sprintf("nothing matches %q", ui.OneLine(p.filter)))
	}
	rows := max(1, height-5) // prompt, filter, "↑ n more", "↓ n more", keys
	off := p.firstRow(ms, rows)
	if off > 0 {
		lines = append(lines, Dim(fmt.Sprintf("↑ %d more", off)))
	}
	keep, used, shown := len(lines), 0, 0
	for i := off; i < len(ms); i++ {
		n := rowLines(ms, off, i)
		if used+n > rows && i > p.cursor {
			break
		}
		if n == 2 {
			lines = append(lines, Dim("── "+ms[i].Group))
		}
		if i == p.cursor {
			keep = len(lines)
		}
		lines = append(lines, row(label(ms[i]), i, p.cursor, width))
		used, shown = used+n, shown+1
	}
	if hidden := len(ms) - off - shown; hidden > 0 {
		lines = append(lines, Dim(fmt.Sprintf("↓ %d more", hidden)))
	}
	lines = append(lines, footer(p.q, own...))
	return fit(lines, width, height, keep)
}

// firstRow is the window's first match: the lowest from which the rows down
// to the cursor's, headings included, fit in rows lines.
func (p pick) firstRow(ms []ui.Option, rows int) int {
	off := p.cursor
	for below := 0; off > 0; off-- {
		below += rowLines(ms, -1, off) // off's lines with a row drawn above it
		if below+rowLines(ms, off-1, off-1) > rows {
			break
		}
	}
	return off
}

// rowLines is how many lines match i takes in a window whose first match is
// off: two when its group's heading is drawn above it, above the window's
// first row or where the group changes, else one.
func rowLines(ms []ui.Option, off, i int) int {
	if ms[i].Group != "" && (i == off || ms[i].Group != ms[i-1].Group) {
		return 2
	}
	return 1
}
