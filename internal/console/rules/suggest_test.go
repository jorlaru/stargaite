package rules

import (
	"reflect"
	"testing"
)

func TestSuggest(t *testing.T) {
	always := []Suggestion{{"./setup.sh alias", "another alias, or a fallback for one"}, {"./setup.sh key", "a key for another app"},
		{"./setup.sh cli usage show", "what was spent"}, {"./setup.sh cli --help", "everything else"}}
	fallback := func(a string) Suggestion {
		return Suggestion{"./setup.sh alias --alias " + a, "a fallback for alias " + a + ", which has one model"}
	}
	uncapped := Suggestion{"./setup.sh cli settings set --budget limit_usd=<usd>,reset_interval=monthly", "a cap on what the instance spends"}
	for _, tc := range []struct {
		facts Facts
		want  []Suggestion
	}{
		{Facts{}, always},
		{Facts{Aliases: map[string]int{"b": 2}}, always},
		{Facts{Aliases: map[string]int{"z": 1, "b": 2, "a": 1}}, append([]Suggestion{fallback("a"), fallback("z")}, always...)},
		{Facts{Aliases: map[string]int{"x y": 1}}, append([]Suggestion{{"./setup.sh alias --alias 'x y'", "a fallback for alias x y, which has one model"}}, always...)},
		{Facts{Aliases: map[string]int{"a": 1}, Uncapped: true}, append([]Suggestion{fallback("a"), uncapped}, always...)},
	} {
		if got := Suggest(tc.facts); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Suggest(%+v) = %+v\nwant %+v", tc.facts, got, tc.want)
		}
	}
}

func TestMissing(t *testing.T) {
	two := map[string]string{"a": "A", "b": "B"}
	for _, tc := range []struct {
		facts Facts
		want  []string
	}{
		{Facts{}, []string{"provider", "alias", "key"}},
		{Facts{Providers: 2, Unresolved: two, Aliases: map[string]int{"main": 1}, Keys: 1}, []string{"provider"}},
		{Facts{Providers: 2, Unresolved: map[string]string{"a": "A"}}, []string{"alias", "key"}},
		{Facts{Providers: 1, Aliases: map[string]int{"main": 1}}, []string{"key"}},
		{Facts{Providers: 1, Aliases: map[string]int{"main": 1}, Keys: 1}, nil},
	} {
		if got := Missing(tc.facts); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Missing(%+v) = %q; want %q", tc.facts, got, tc.want)
		}
	}
}

// TestSuggestRebuildAndUpgrade: a rebuild when the proxy's and the clone's
// versions differ and neither is dev, then an upgrade when the clone's
// upstream has new commits, before what is always there.
func TestSuggestRebuildAndUpgrade(t *testing.T) {
	rebuild := Suggestion{"./setup.sh upgrade --rebuild", "the proxy runs v1, this clone is v2"}
	upgrade := Suggestion{"./setup.sh upgrade", "3 new commit(s) on origin/main"}
	with := func(running, clone string, ahead int) Facts {
		f := Facts{Running: running, Clone: clone, Ahead: ahead}
		if ahead > 0 {
			f.Upstream = "origin/main"
		}
		return f
	}
	for _, tc := range []struct {
		facts Facts
		want  []Suggestion
	}{
		{with("v1", "v2", 0), []Suggestion{rebuild}},
		{with("dev", "v2", 0), nil},
		{with("v1", "dev", 0), nil},
		{with("v2", "v2", 0), nil},
		{with("v1", "v2", 3), []Suggestion{rebuild, upgrade}},
		{with("v2", "v2", 3), []Suggestion{upgrade}},
	} {
		if got := Upgrades(tc.facts); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("Upgrades(%+v) = %+v\nwant %+v", tc.facts, got, tc.want)
		}
		if got := Suggest(tc.facts); len(tc.want) > 0 && !reflect.DeepEqual(got[:len(tc.want)], tc.want) {
			t.Errorf("Suggest(%+v) = %+v", tc.facts, got)
		}
	}
}

// TestSuggestRelease: at a release, another running version is an upgrade,
// which pulls the release's image, never a rebuild from source.
func TestSuggestRelease(t *testing.T) {
	want := []Suggestion{{"./setup.sh upgrade", "the proxy runs v0.1.0, this clone is release v0.2.0"}}
	if got := Upgrades(Facts{Release: true, Running: "v0.1.0", Clone: "v0.2.0"}); !reflect.DeepEqual(got, want) {
		t.Errorf("Upgrades = %+v, want %+v", got, want)
	}
	if got := Upgrades(Facts{Release: true, Running: "v0.2.0", Clone: "v0.2.0"}); got != nil {
		t.Errorf("the release runs: Upgrades = %+v", got)
	}
}
