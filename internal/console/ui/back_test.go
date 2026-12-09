package ui

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

// backFront answers from script, "esc" being Esc (ErrBack where the
// question goes back, else ErrLeave), and keeps what it was asked and shown.
type backFront struct {
	t      *testing.T
	script []string
	asked  []string // ID, then "<" where Esc went back
	shown  []string // said lines and records
}

func (f *backFront) Ask(_ context.Context, q Question) (string, error) {
	if len(f.script) == 0 {
		f.t.Fatalf("question %s asked with no answer left", q.ID)
	}
	a := f.script[0]
	f.script = f.script[1:]
	f.asked = append(f.asked, q.ID+map[bool]string{true: "<"}[q.Back])
	switch {
	case a == "esc" && q.Back:
		return "", ErrBack
	case a == "esc":
		return "", ErrLeave
	}
	return a, nil
}

func (f *backFront) Show(_ context.Context, text string) error {
	f.shown = append(f.shown, text)
	return nil
}

func (f *backFront) Record(_ context.Context, q Question, shown string) error {
	f.shown = append(f.shown, "✓ "+q.ID+" "+shown)
	return nil
}

func backSteps() []Step { return []Step{{ID: "s", Title: "S"}} }

// askFour is a task of four questions, the second a secret, saying a line
// before each.
func askFour(u *UI) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		var got []string
		for _, id := range []string{"a", "key", "c", "d"} {
			if err := u.Say(ctx, "before "+id); err != nil {
				return "", err
			}
			ask := u.Text
			if id == "key" {
				ask = u.Secret
			}
			v, err := ask(ctx, Question{ID: id, Step: "s", Prompt: id})
			if err != nil {
				return "", err
			}
			got = append(got, v)
		}
		return strings.Join(got, ","), nil
	}
}

func TestBackReplaysQuietly(t *testing.T) {
	f := &backFront{t: t, script: []string{"1", "s3cret", "3", "esc", "33", "4"}}
	u := New(f, nil)
	out, err := u.Run(t.Context(), backSteps(), askFour(u))
	if err != nil || out != "1,s3cret,33,4" {
		t.Fatalf("%q, %v", out, err)
	}
	// Esc at d went back to c; a and the secret came from the replay.
	if want := []string{"a", "key<", "c<", "d<", "c<", "d<"}; !slices.Equal(f.asked, want) {
		t.Errorf("asked %v; want %v", f.asked, want)
	}
	want := []string{"before a", "✓ a 1", "before key", "✓ key (hidden)", "before c", "✓ c 3", "before d", "back to: c", "✓ c 33", "before d", "✓ d 4"}
	if !slices.Equal(f.shown, want) {
		t.Errorf("shown %q; want %q", f.shown, want)
	}
	if strings.Contains(strings.Join(f.shown, "\n"), "s3cret") {
		t.Error("the secret was printed")
	}
}

func TestBackStepByStepThenLeave(t *testing.T) {
	f := &backFront{t: t, script: []string{"1", "s3cret", "3", "esc", "esc", "esc", "esc"}}
	u := New(f, nil)
	if _, err := u.Run(t.Context(), backSteps(), askFour(u)); !errors.Is(err, ErrLeave) {
		t.Fatalf("%v; want ErrLeave", err)
	}
	// d back to c, c to key, key to a, and a, the first, leaves.
	if want := []string{"a", "key<", "c<", "d<", "c<", "key<", "a"}; !slices.Equal(f.asked, want) {
		t.Errorf("asked %v; want %v", f.asked, want)
	}
}

func TestBackStopsWhereTheReadDiffers(t *testing.T) {
	f := &backFront{t: t, script: []string{"x", "y", "esc", "z", "w", "v"}}
	u := New(f, nil)
	runs := 0
	_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
		runs++
		first := Question{ID: "a", Step: "s", Prompt: "a"}
		if runs > 1 {
			first.Check = func(v string) error { // a read now answers otherwise
				if v == "x" {
					return errors.New("x is taken now")
				}
				return nil
			}
		}
		for _, q := range []Question{first, {ID: "b", Step: "s"}, {ID: "c", Step: "s"}} {
			if _, err := u.Text(ctx, q); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"a", "b<", "c<", "a", "b<", "c<"}; !slices.Equal(f.asked, want) {
		t.Errorf("asked %v; want %v", f.asked, want)
	}
}

func TestBackEndsAtAChange(t *testing.T) {
	f := &backFront{t: t, script: []string{"1", "check", "esc"}}
	u := New(f, nil)
	var opened bool
	_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
		if _, err := u.Text(ctx, Question{ID: "a", Step: "s"}); err != nil {
			return "", err
		}
		b, err := u.Paid(ctx, Question{ID: "pay", Step: "s"}, 1)
		if err != nil {
			return "", err
		}
		opened = b != nil
		_, err = u.Text(ctx, Question{ID: "c", Step: "s"})
		return "", err
	})
	if !errors.Is(err, ErrLeave) || !opened {
		t.Fatalf("%v, opened %v; want ErrLeave after the check", err, opened)
	}
	if want := []string{"a", "pay<", "c"}; !slices.Equal(f.asked, want) {
		t.Errorf("asked %v; want %v", f.asked, want)
	}
}

// TestBackNeverCrossesAnEndedStage: Esc on part two's first question
// leaves, and so does Esc on the outer question after the parts.
func TestBackNeverCrossesAnEndedStage(t *testing.T) {
	for _, script := range [][]string{{"p", "1", "esc"}, {"p", "1", "2", "esc"}} {
		f := &backFront{t: t, script: script}
		u := New(f, nil)
		_, err := u.Run(t.Context(), []Step{{ID: "one", Title: "One"}, {ID: "two", Title: "Two"}}, func(ctx context.Context) (string, error) {
			if _, err := u.Text(ctx, Question{ID: "pre", Step: "one"}); err != nil {
				return "", err
			}
			for _, part := range []string{"one", "two"} {
				if _, err := u.Stages(ctx, map[string]string{"s": part}, backSteps(), func(ctx context.Context) (string, error) {
					return u.Text(ctx, Question{ID: part, Step: "s"})
				}); err != nil {
					return "", err
				}
			}
			_, err := u.Text(ctx, Question{ID: "post", Step: "two"})
			return "", err
		})
		want := []string{"pre", "one", "two", "post"}[:len(script)]
		if !errors.Is(err, ErrLeave) || !slices.Equal(f.asked, want) {
			t.Errorf("%v, asked %v; want ErrLeave, %v", err, f.asked, want)
		}
	}
}

func TestBackSkipsFlagAnswers(t *testing.T) {
	f := &backFront{t: t, script: []string{"esc"}}
	u := New(f, map[string]string{"a": "1"})
	_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
		for _, id := range []string{"a", "b"} {
			if _, err := u.Text(ctx, Question{ID: id, Flag: id, Step: "s"}); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if !errors.Is(err, ErrLeave) || !slices.Equal(f.asked, []string{"b"}) {
		t.Fatalf("%v, asked %v; want b asked once, Esc leaving", err, f.asked)
	}
}

func TestBackEscDuringAReplayWork(t *testing.T) {
	f := &backFront{t: t, script: []string{"1", "ok", "2", "esc", "esc", "esc"}}
	u := New(f, nil)
	_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
		if _, err := u.Text(ctx, Question{ID: "a", Step: "s"}); err != nil {
			return "", err
		}
		if err := u.Work(ctx, Question{ID: "w", Step: "s"}, func(context.Context) error { return nil }); err != nil {
			return "", err
		}
		for _, id := range []string{"b", "c"} {
			if _, err := u.Text(ctx, Question{ID: id, Step: "s"}); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	// Esc at c goes back toward b; Esc on the replay's work is one more, to a.
	if want := []string{"a", "w", "b<", "c<", "w<", "a"}; !errors.Is(err, ErrLeave) || !slices.Equal(f.asked, want) {
		t.Fatalf("%v, asked %v; want ErrLeave, %v", err, f.asked, want)
	}
}

// TestBackWorkWithNothingBehind: a replay's work before the first question
// has nothing to go back to, so its keys say leave, as the first question's.
func TestBackWorkWithNothingBehind(t *testing.T) {
	f := &backFront{t: t, script: []string{"ok", "1", "esc", "esc"}}
	u := New(f, nil)
	_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
		if err := u.Work(ctx, Question{ID: "w", Step: "s"}, func(context.Context) error { return nil }); err != nil {
			return "", err
		}
		for _, id := range []string{"a", "b"} {
			if _, err := u.Text(ctx, Question{ID: id, Step: "s"}); err != nil {
				return "", err
			}
		}
		return "", nil
	})
	if want := []string{"w", "a", "b<", "w"}; !errors.Is(err, ErrLeave) || !slices.Equal(f.asked, want) {
		t.Fatalf("%v, asked %v; want ErrLeave, %v", err, f.asked, want)
	}
}

func TestBackDivergingPathAsks(t *testing.T) {
	for name, change := range map[string]func(*Question){
		"id":   func(q *Question) { q.ID = "z" },
		"item": func(q *Question) { q.Item = "other" },
	} {
		f := &backFront{t: t, script: []string{"1", "2", "esc", "9", "2", "3"}}
		u := New(f, nil)
		runs := 0
		_, err := u.Run(t.Context(), backSteps(), func(ctx context.Context) (string, error) {
			runs++
			first := Question{ID: "a", Step: "s", Item: "one"}
			if runs > 1 {
				change(&first) // a read now leads elsewhere
			}
			for _, q := range []Question{first, {ID: "b", Step: "s"}, {ID: "c", Step: "s"}} {
				if _, err := u.Text(ctx, q); err != nil {
					return "", err
				}
			}
			return "", nil
		})
		if want := []string{"a", "b<", "c<", first(change), "b<", "c<"}; err != nil || !slices.Equal(f.asked, want) {
			t.Errorf("%s: %v, asked %v; want %v", name, err, f.asked, want)
		}
	}
}

// first is the ID of the first question once change has applied.
func first(change func(*Question)) string {
	q := Question{ID: "a"}
	change(&q)
	return q.ID
}
