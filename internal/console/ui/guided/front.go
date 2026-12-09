package guided

import (
	"context"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/jorlaru/stargaite/internal/console/piece"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

// Front is the session goroutine's side of the bridge: a ui.Front that
// sends each question to the program and waits for its answer.
type Front struct {
	p       *tea.Program
	profile colorprofile.Profile // of what it prints above the frame
}

// NewFront returns the bridge to p, which runs a Model with the options of
// environ.
func NewFront(p *tea.Program, environ []string) *Front {
	return &Front{p: p, profile: profile(Allowed(environ))}
}

// Ask shows q and waits for its answer, or for ctx to end. After the
// program has exited, Send delivers nothing, so the wait on ctx is what
// frees the session: main cancels it when Run returns.
func (f *Front) Ask(ctx context.Context, q ui.Question) (string, error) {
	reply := make(chan result, 1)
	f.p.Send(askMsg{q: q, reply: reply})
	select {
	case r := <-reply:
		return r.text, r.err
	case <-ctx.Done():
		f.p.Send(cancelMsg{reply: reply})
		return "", ctx.Err()
	}
}

// Show prints text, already cleaned, above the frame as activity.
func (f *Front) Show(ctx context.Context, text string) error {
	return f.ShowAs(ctx, ui.RoleActivity, text)
}

// ShowAs prints text, already cleaned, above the frame in role (phase-8
// design section 5.1): what the reader asked for as it is, the rest behind a
// gutter, activity dim, warnings yellow, errors red.
func (f *Front) ShowAs(ctx context.Context, role ui.Role, text string) error {
	return f.print(ctx, styled(role, text))
}

// styled is text drawn in role.
func styled(role ui.Role, text string) string {
	if role == ui.RoleOutput {
		return text
	}
	paint := map[ui.Role]func(string) string{ui.RoleWarn: piece.Yellow, ui.RoleError: piece.Red, ui.RoleGood: piece.Green}[role]
	if paint == nil {
		paint = piece.Dim
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		lines[i] = paint("│ " + l)
	}
	return strings.Join(lines, "\n")
}

// Record keeps an answered question above the frame.
func (f *Front) Record(ctx context.Context, q ui.Question, shown string) error {
	return f.print(ctx, recorded(q, shown))
}

// recorded is the line that keeps q answered: ✓, its prompt dim, and
// shown, already cleaned.
func recorded(q ui.Question, shown string) string {
	return piece.Green("✓") + " " + piece.Dim(q.Prompt) + " " + shown
}

// print prints text above the frame, and returns once it is printed, so the
// lines of a session keep their order. Bubble Tea writes such a line as it
// is, past the colour profile it draws frames in (cursed_renderer.go,
// insertAbove), so print applies the profile itself: no colour under
// NO_COLOR.
func (f *Front) print(ctx context.Context, text string) error {
	var b strings.Builder
	_, _ = (&colorprofile.Writer{Forward: &b, Profile: f.profile}).Write([]byte(text))
	done := make(chan struct{})
	f.p.Send(sayMsg{text: b.String(), done: done})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Done ends the program gracefully once the session has returned.
func (f *Front) Done() { f.p.Send(doneMsg{}) }

// Options are the program's options (docs/design/phase-7.md section 3): it
// ends with ctx, leaves signals to main, sees only the allowed environment
// and detects no colour profile. Bubble Tea's own catch of a panic in the
// model is kept: its restore of the terminal is verified.
func Options(ctx context.Context, environ []string) []tea.ProgramOption {
	env := Allowed(environ)
	return []tea.ProgramOption{
		tea.WithContext(ctx),
		tea.WithoutSignalHandler(),
		tea.WithEnvironment(env),
		tea.WithColorProfile(profile(env)),
	}
}

// Allowed keeps TERM, COLORTERM, NO_COLOR, LANG and LC_*: what drawing
// needs, and nothing that leads Bubble Tea to detect or run anything. The
// result is never nil: Bubble Tea reads nil as the whole process environment.
func Allowed(environ []string) []string {
	out := []string{}
	for _, kv := range environ {
		k, _, _ := strings.Cut(kv, "=")
		if k == "TERM" || k == "COLORTERM" || k == "NO_COLOR" || k == "LANG" || strings.HasPrefix(k, "LC_") {
			out = append(out, kv)
		}
	}
	return out
}

// profile is ANSI, or ASCII when NO_COLOR is set, even empty.
func profile(env []string) colorprofile.Profile {
	for _, kv := range env {
		if strings.HasPrefix(kv, "NO_COLOR=") {
			return colorprofile.ASCII
		}
	}
	return colorprofile.ANSI
}
