// Package workflow checks the hosted workflows as files, with no network
// (docs/design/phase-8.md sections 7 and 8): every action pinned by commit
// hash, the release started only by a tag, write permissions only in its
// release job, and the live check of the presets started only by hand, each
// key in one step of a job in the environment live. make check also runs
// actionlint over them.
package workflow

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

var (
	pinned  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+(/[A-Za-z0-9_./-]+)?@[0-9a-f]{40}$`)
	version = regexp.MustCompile(`^# v[0-9]+\.[0-9]+\.[0-9]+$`)
	// builder is the one buildx create line: its BuildKit pinned by digest.
	builder = regexp.MustCompile(`(?m)^ *docker buildx create --use --driver-opt image=moby/buildkit:v[0-9]+\.[0-9]+\.[0-9]+@sha256:[0-9a-f]{64}$`)
)

// workflow is the part of a workflow file the checks read.
type workflow struct {
	On          map[string]any `yaml:"on"`
	Permissions any            `yaml:"permissions"`
	Jobs        map[string]struct {
		Needs       any               `yaml:"needs"`
		If          string            `yaml:"if"`
		Timeout     int               `yaml:"timeout-minutes"`
		Environment string            `yaml:"environment"`
		Permissions map[string]string `yaml:"permissions"`
		Container   struct {
			Image string `yaml:"image"`
		} `yaml:"container"`
		Steps []struct {
			Uses string            `yaml:"uses"`
			With map[string]any    `yaml:"with"`
			Run  string            `yaml:"run"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

func load(t *testing.T, name string) ([]byte, workflow) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return data, w
}

// uses is every uses: value of a document, with the comment on its line.
func uses(n *yaml.Node, out *[][2]string) {
	for i := 0; i+1 < len(n.Content); i++ {
		if k, v := n.Content[i], n.Content[i+1]; n.Kind == yaml.MappingNode && i%2 == 0 && k.Value == "uses" && v.Kind == yaml.ScalarNode {
			*out = append(*out, [2]string{v.Value, v.LineComment})
		}
	}
	for _, c := range n.Content {
		uses(c, out)
	}
}

// pinErrors names each uses: that is neither a local workflow nor
// owner/repo[/path]@<commit> with its version as the line's comment.
func pinErrors(data []byte) []string {
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return []string{err.Error()}
	}
	var list [][2]string
	uses(&doc, &list)
	var bad []string
	for _, u := range list {
		if !strings.HasPrefix(u[0], "./") && (!pinned.MatchString(u[0]) || !version.MatchString(u[1])) {
			bad = append(bad, u[0]+" "+u[1])
		}
	}
	return bad
}

// TestWorkflowPins: every action of every workflow is pinned by its commit,
// its version named beside it. A tag, a branch or a short hash fails.
func TestWorkflowPins(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", ".github", "workflows", "*.yml"))
	if err != nil || len(files) < 2 {
		t.Fatalf("workflows %q, error %v", files, err)
	}
	for _, f := range files {
		data, _ := load(t, filepath.Base(f))
		if bad := pinErrors(data); len(bad) > 0 {
			t.Errorf("%s: not pinned by commit: %q", f, bad)
		}
	}
	for _, broken := range []string{
		"steps:\n  - uses: actions/checkout@v7 # v7.0.1\n",
		"steps:\n  - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1\n",
		"steps:\n  - uses: actions/checkout@3d3c42e # v7.0.1\n",
	} {
		if len(pinErrors([]byte(broken))) == 0 {
			t.Errorf("passed: %q", broken)
		}
	}
}

// TestReleaseWorkflow: the release runs on a pushed version tag only, of the
// two forms setup.sh takes, one run per tag at a time; it has no permission
// at the top; its checks job reads its contents and no more; its release
// job always waits for the checks and the environment release, is bounded,
// and alone may write; the tag reaches no run: script as an expression. The
// checkout keeps no credential, BuildKit is pinned by digest, a published
// release is never pushed again, nothing retries a download, the image is
// signed by its digest and the release made from the tag pushed.
func TestReleaseWorkflow(t *testing.T) {
	data, w := load(t, "release.yml")
	push, _ := w.On["push"].(map[string]any)
	tags, _ := push["tags"].([]any)
	if len(w.On) != 1 || len(push) != 1 || !slices.Equal(tags, []any{"v[0-9]+.[0-9]+.[0-9]+", "v[0-9]+.[0-9]+.[0-9]+-rc.[0-9]+"}) {
		t.Errorf("on: %v, want push: tags: the two version patterns only", w.On)
	}
	if p, ok := w.Permissions.(map[string]any); !ok || len(p) != 0 {
		t.Errorf("top-level permissions %v, want {}", w.Permissions)
	}
	if p := w.Jobs["check"].Permissions; !maps.Equal(p, map[string]string{"contents": "read"}) {
		t.Errorf("check job permissions %v, want contents: read", p)
	}
	text := string(data)
	for _, want := range []string{
		"concurrency:\n  group: release-${{ github.ref }}\n  cancel-in-progress: false\n",
		"persist-credentials: false\n", "curl-retries: '0'\n", "cosign sign --yes \"$image\"\n", "gh release create \"$VERSION\" --verify-tag ",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("release.yml lacks %q", want)
		}
	}
	view, build := strings.Index(text, "if gh release view \"$VERSION\""), strings.Index(text, "docker buildx build")
	if view < 0 || build < view || strings.Count(text, "buildx create") != 1 || !builder.MatchString(text) {
		t.Errorf("a published release is not refused before the build, or BuildKit is not pinned by digest")
	}
	for name, job := range w.Jobs {
		for scope, level := range job.Permissions {
			if level == "write" && name != "release" {
				t.Errorf("job %s may write %s", name, scope)
			}
		}
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "github.ref_name") || strings.Contains(s.Run, "${{") {
				t.Errorf("job %s: an expression in a run: script: %q", name, s.Run)
			}
		}
	}
	r, ok := w.Jobs["release"]
	if !ok || r.Needs != "check" || r.If != "" || r.Timeout == 0 || r.Timeout > 60 || r.Environment != "release" {
		t.Errorf("release job: %+v", r)
	}
	for _, scope := range []string{"contents", "packages", "id-token"} {
		if r.Permissions[scope] != "write" {
			t.Errorf("release job: %s is %q, want write", scope, r.Permissions[scope])
		}
	}
	if !strings.Contains(string(data), "VERSION: ${{ github.ref_name }}") || strings.Contains(string(data), ":latest") {
		t.Errorf("the tag does not reach the steps through VERSION, or a :latest tag is pushed")
	}
}

// TestCIWorkflow: ci.yml reads and no more, and the release can call it.
func TestCIWorkflow(t *testing.T) {
	_, w := load(t, "ci.yml")
	if p, ok := w.Permissions.(map[string]any); !ok || len(p) != 1 || p["contents"] != "read" {
		t.Errorf("permissions %v, want contents: read", w.Permissions)
	}
	if _, ok := w.On["workflow_call"]; !ok {
		t.Errorf("on: %v lacks workflow_call", w.On)
	}
	for name, job := range w.Jobs {
		if slices.Contains(slices.Collect(maps.Values(job.Permissions)), "write") {
			t.Errorf("job %s may write", name)
		}
	}
}

// TestLivePresetsWorkflow: live-presets.yml starts only by hand and never
// runs twice at once; it has no permission at the top and each job reads its
// contents and no more, in the Go image of the Makefile, for at most 10
// minutes. Its one secret is the key of the job's preset, in the environment
// of one step, in a job in the environment live, whose one command is the
// check; no run: script holds an expression, the input reaches the plan
// through its environment only and is read nowhere else, the preset jobs are
// the plan's matrix and nothing more, run only when it holds a preset, and
// cancellable; each checkout keeps no credential, and nothing retries or
// runs the dry flow of the tests.
func TestLivePresetsWorkflow(t *testing.T) {
	data, w := load(t, "live-presets.yml")
	if _, ok := w.On["workflow_dispatch"]; !ok || len(w.On) != 1 {
		t.Errorf("on: %v, want workflow_dispatch only", w.On)
	}
	if p, ok := w.Permissions.(map[string]any); !ok || len(p) != 0 {
		t.Errorf("top-level permissions %v, want {}", w.Permissions)
	}
	makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	image := regexp.MustCompile(`(?m)^GO_IMAGE +:= (\S+)$`).FindSubmatch(makefile)
	text := string(data)
	for _, want := range []string{
		"concurrency:\n  group: live-presets\n  cancel-in-progress: true\n",
		"  workflow_dispatch:\n    inputs:\n      presets:\n",
		"PRESETS: ${{ inputs.presets }}\n",
		"    if: needs.plan.outputs.count != '0'\n",
		"      matrix:\n        include: ${{ fromJSON(needs.plan.outputs.matrix) }}\n    steps:\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("live-presets.yml lacks %q", want)
		}
	}
	for _, banned := range []string{"retry", "continue-on-error", "-dry", "schedule", "pull_request", "always()", "cancelled()"} {
		if strings.Contains(text, banned) {
			t.Errorf("live-presets.yml holds %q", banned)
		}
	}
	// The declaration and its one reference: inputs.x, inputs['x'] and
	// github.event.inputs all count.
	if strings.Count(text, "inputs") != 2 {
		t.Errorf("an input is read other than through the environment of the plan")
	}
	loop := regexp.MustCompile(`\|\||\buntil\b|\bwhile\b|\bfor\b`)
	keys, checkouts := 0, 0
	for name, job := range w.Jobs {
		if job.Timeout < 1 || job.Timeout > 10 || !maps.Equal(job.Permissions, map[string]string{"contents": "read"}) ||
			image == nil || job.Container.Image != string(image[1]) {
			t.Errorf("job %s: timeout %d, permissions %v, image %q", name, job.Timeout, job.Permissions, job.Container.Image)
		}
		for _, s := range job.Steps {
			if strings.Contains(s.Run, "${{") || strings.Contains(s.Run, "secrets") {
				t.Errorf("job %s: an expression in a run: script: %q", name, s.Run)
			}
			if loop.MatchString(s.Run) {
				t.Errorf("job %s: a retry or a loop in a run: script: %q", name, s.Run)
			}
			if s.Uses != "" {
				checkouts++
				if !strings.HasPrefix(s.Uses, "actions/checkout@") || s.With["persist-credentials"] != false {
					t.Errorf("job %s: %s with %v, want a checkout with persist-credentials: false", name, s.Uses, s.With)
				}
			}
			for k, v := range s.Env {
				if !strings.Contains(v, "secrets") {
					continue
				}
				keys++
				if k != "LIVE_KEY" || v != "${{ secrets[format('STARGAITE_LIVE_{0}_KEY', matrix.env)] }}" || job.Environment != "live" ||
					s.Run != `"$RUNNER_TEMP/live" preset -stargaite "$RUNNER_TEMP/stargaite" -contract "$RUNNER_TEMP/contract.test"` {
					t.Errorf("job %s: secret %s=%s in environment %q, for %q", name, k, v, job.Environment, s.Run)
				}
			}
		}
	}
	if keys != 1 || strings.Count(text, "secrets") != 1 || checkouts != 2 {
		t.Errorf("%d steps hold a key, the file names secrets %d times, %d steps use an action; want 1, 1 and 2", keys, strings.Count(text, "secrets"), checkouts)
	}
}
