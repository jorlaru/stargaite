package piece

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// The guided console's styles (phase-8 design section 5.1), each an SGR
// sequence fixed at compile time. Under NO_COLOR the program's colour
// profile drops the colours and keeps bold, faint and reverse
// (colorprofile@v0.4.3/writer.go, handleSgr).
const (
	reset = "\x1b[m"
	// selected is the selected row: reverse video of cyan text, a cyan bar;
	// its reverse and bold stay without colour.
	selected = "\x1b[1;7;36m"
)

// Dim is activity, pending steps, words of the keys line.
func Dim(s string) string { return "\x1b[2m" + s + reset }

// Green is a done step and a kept answer's ✓.
func Green(s string) string { return "\x1b[32m" + s + reset }

// Yellow is a warning.
func Yellow(s string) string { return "\x1b[33m" + s + reset }

// Red is an error.
func Red(s string) string { return "\x1b[31m" + s + reset }

// cyan is a key's name.
func cyan(s string) string { return "\x1b[36m" + s + reset }

// Strong is bold cyan: the task's name, the current step.
func Strong(s string) string { return "\x1b[1;36m" + s + reset }

// row is s as row i of a list whose cursor is at cursor: the selected one
// is a bar the whole width, the others are indented by two spaces.
func row(s string, i, cursor, width int) string {
	if i != cursor {
		return "  " + s
	}
	s = ansi.Truncate("› "+s, width, "…")
	return selected + s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s))) + reset
}

// keys is the keys line: pairs of a key's name, cyan, and its words, dim.
func keys(pairs ...string) string {
	parts := make([]string, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, cyan(pairs[i])+" "+Dim(pairs[i+1]))
	}
	return strings.Join(parts, "  ")
}
