package guided

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/jorlaru/stargaite/internal/console/ui"
)

// esc sends Esc and returns how many frames were drawn before it.
func (h *harness) esc() int {
	h.mu.Lock()
	n := len(h.frames)
	h.mu.Unlock()
	h.p.Send(key(tea.KeyEscape))
	return n
}

// waitAfter waits for a frame, past the first n, holding every one of s.
func (h *harness) waitAfter(n int, s ...string) {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		h.mu.Lock()
		for _, f := range h.frames[n:] {
			if allIn(f.Content, s) {
				h.mu.Unlock()
				return
			}
		}
		h.mu.Unlock()
		select {
		case <-h.seen:
		case <-deadline:
			h.t.Fatalf("no frame holds %q; last:\n%s", s, h.lastFrame())
		}
	}
}

func allIn(content string, s []string) bool {
	for _, x := range s {
		if !strings.Contains(content, x) {
			return false
		}
	}
	return true
}

// TestGuidedAddProvidersBack: from the key back to each question before it,
// the answers before it kept on screen; the first question leaves; nothing
// was added, written or called.
func TestGuidedAddProvidersBack(t *testing.T) {
	h := start(t)
	w := newAddWorld(t, ":")
	env := w.env(t)
	done := w.add(h, nil)
	w.toKey(h)
	if !strings.Contains(h.lastFrame(), "esc back") {
		t.Errorf("the key's keys line:\n%s", h.lastFrame())
	}
	for _, prompt := range []string{"the variable for its credential", "its base URL", "its protocol", "a name for the service"} {
		h.waitAfter(h.esc(), prompt, "esc back")
	}
	h.waitAfter(h.esc(), "Which providers do you want to add?", "esc leave")
	said := h.said()
	for _, kept := range []string{"✓ a name for the service acme", "✓ its protocol openai", "✓ its base URL http://127.0.0.1:" + w.port + "/v1"} {
		if !strings.Contains(said, kept) {
			t.Errorf("%q is not on screen:\n%s", kept, said)
		}
	}
	if strings.Count(said, "a name for the service acme") != 1 {
		t.Errorf("a replay printed an answer again:\n%s", said)
	}
	h.esc()
	if r := ended(t, done, 5*time.Second); !errors.Is(r.err, ui.ErrLeave) {
		t.Fatalf("%+v; want ErrLeave", r)
	}
	if w.env(t) != env || w.count() != 0 || w.added() != 0 || w.ups(t) != 0 {
		t.Errorf(".env %q, %d requests, %d providers add, %d compose up", w.env(t), w.count(), w.added(), w.ups(t))
	}
}

// TestGuidedAddProvidersBackFromTheKey: going back to the variable and on,
// the key asked again is checked once and the provider added once.
func TestGuidedAddProvidersBackFromTheKey(t *testing.T) {
	h := start(t)
	w := newAddWorld(t, ":")
	done := w.add(h, map[string]string{"yes": "yes"})
	w.toKey(h)
	h.waitAfter(h.esc(), "the variable for its credential", "esc back")
	h.mu.Lock()
	n := len(h.frames)
	h.mu.Unlock()
	h.choose("ANTHROPIC_API_KEY")
	h.waitAfter(n, "typed hidden", "esc back")
	h.typeText("good")
	h.enter()
	if r := ended(t, done, 5*time.Second); r.err != nil {
		t.Fatalf("%v\n%s", r.err, h.said())
	}
	if w.count() != 1 || w.added() != 1 || w.ups(t) != 1 || !strings.Contains(w.env(t), "\nANTHROPIC_API_KEY='good'\n") {
		t.Errorf("%d requests, %d providers add, .env %q", w.count(), w.added(), w.env(t))
	}
	if strings.Contains(h.said(), "good\n") {
		t.Errorf("the key was printed:\n%s", h.said())
	}
}

// TestGuidedMakeAliasBack: from the effort back to each question before it;
// the alias's name, the first, leaves; nothing was added.
func TestGuidedMakeAliasBack(t *testing.T) {
	h := start(t)
	w := newAliasWorld(t)
	done := w.run(h, "Make an alias", nil)
	h.waitShown("a name for the alias")
	h.choose("fb")
	h.waitShown("Which provider has the model?")
	h.choose("mock")
	h.waitShown("Which model of mock?")
	h.choose("m")
	h.waitShown("Fallback 1 of 2")
	h.enter()
	h.waitShown("a default reasoning effort")
	for _, prompt := range []string{"Fallback 1 of 2", "Which model of mock?", "Which provider has the model?"} {
		h.waitAfter(h.esc(), prompt, "esc back")
	}
	h.waitAfter(h.esc(), "a name for the alias", "esc leave")
	if said := h.said(); !strings.Contains(said, "✓ a name for the alias your clients call fb") {
		t.Errorf("the name is not on screen:\n%s", said)
	}
	h.esc()
	if r := ended(t, done, 5*time.Second); !errors.Is(r.err, ui.ErrLeave) {
		t.Fatalf("%+v; want ErrLeave", r)
	}
	if n := w.writes(); n != 0 {
		t.Errorf("%d writes", n)
	}
}

// TestGuidedMakeAliasLeavesAfterAWrite: at the paid step, after the target
// was added, Esc leaves, and the target is added once.
func TestGuidedMakeAliasLeavesAfterAWrite(t *testing.T) {
	h := start(t)
	w := newAliasWorld(t)
	done := w.run(h, "Make an alias", nil)
	toPaid(t, h, false)
	if !strings.Contains(h.lastFrame(), "esc leave") {
		t.Errorf("the paid step's keys line:\n%s", h.lastFrame())
	}
	h.esc()
	if r := ended(t, done, 5*time.Second); !errors.Is(r.err, ui.ErrLeave) {
		t.Fatalf("%+v; want ErrLeave", r)
	}
	if n := w.writes(); n != 1 {
		t.Errorf("%d writes; want the one targets add", n)
	}
}

// writes counts the CLI calls off the read allowlist, dry runs aside.
func (w *aliasWorld) writes() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, a := range w.argvs {
		if strings.HasPrefix(a, "targets add") || strings.HasPrefix(a, "models add") || strings.HasPrefix(a, "providers add") {
			n++
		}
	}
	return n
}

func (w *addWorld) added() int { w.mu.Lock(); defer w.mu.Unlock(); return w.adds }

// ups counts the fake docker's compose up runs.
func (w *addWorld) ups(t *testing.T) int {
	b, err := os.ReadFile(w.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "compose up")
}
