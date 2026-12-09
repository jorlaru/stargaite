package setup

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The images of the releases v0.1.0 and v0.2.0, as image.txt names them.
const (
	releaseImage  = "ghcr.io/example/stargaite@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	releaseImage2 = "ghcr.io/example/stargaite@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	releaseBase   = "https://github.com/example/stargaite/releases/download/"
)

// releaseConsole is the asset name of the console for this machine.
var releaseConsole = "stargaite-console-linux-" + runtime.GOARCH

// releaseClone is a clone at a detached HEAD tagged v0.1.0 and, annotated,
// v0.1.0-rc.1, the candidate that git describe names; its origin is on
// github.com. FAKE_RELEASE, the returned directory, holds the assets of
// release v0.1.0, which the shim's curl serves. without lists shims left out.
func releaseClone(t *testing.T, without ...string) (*run, string) {
	t.Helper()
	assets := t.TempDir()
	r := newRun(t, []string{"SRC=v", "FAKE_RELEASE=" + assets}, without...)
	gitIn(t, r.dir, "init", "-q")
	gitIn(t, r.dir, "add", "setup.sh", "compose.yaml")
	gitIn(t, r.dir, "commit", "-q", "-m", "first")
	gitIn(t, r.dir, "tag", "v0.1.0")
	gitIn(t, r.dir, "tag", "-a", "-m", "candidate", "v0.1.0-rc.1")
	gitIn(t, r.dir, "remote", "add", "origin", "https://github.com/example/stargaite.git")
	gitIn(t, r.dir, "switch", "-q", "--detach", "v0.1.0")
	releaseAssets(t, assets, consoleV1, releaseImage)
	return r, assets
}

// releaseAssets writes a release's assets into dir as the workflow publishes
// them: console as the console for this machine, a console of another
// platform, image.txt naming image, and SHA256SUMS over the three.
func releaseAssets(t *testing.T, dir, console, image string) {
	t.Helper()
	data, err := os.ReadFile(console)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{releaseConsole: data, "stargaite-console-darwin-arm64": []byte("another platform\n"), "image.txt": []byte(image + "\n")}
	var sums strings.Builder
	for _, name := range slices.Sorted(maps.Keys(files)) {
		writeAsset(t, dir, name, files[name])
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(files[name]), name)
	}
	writeAsset(t, dir, "SHA256SUMS", []byte(sums.String()))
}

func writeAsset(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// urls are the URLs curl was given, in order.
func (r *run) urls() []string {
	var list []string
	for _, c := range r.calls() {
		if c.Argv[0] == "curl" {
			list = append(list, c.Argv[len(c.Argv)-1])
		}
	}
	return list
}

// built is how many calls built or pulled an image or the console.
func (r *run) built() int {
	return r.count("docker", "docker build") + r.count("docker", "compose build") + r.count("docker", "up -d --build") + r.count("docker", "docker pull")
}

// TestReleaseInstall: at a release tag the first run downloads the release's
// console and pulls its image by digest, building neither: three downloads,
// each over HTTPS only, bounded and never retried, from the release of the
// final tag, not of the candidate on the same commit. The image is tagged
// with the name compose.yaml gives it, its name by digest then removed, and
// .env never names it. The next run downloads nothing.
func TestReleaseInstall(t *testing.T) {
	r, _ := releaseClone(t)
	if v := gitIn(t, r.dir, "describe", "--tags", "--always", "--dirty"); v != "v0.1.0-rc.1" {
		t.Fatalf("git describe names %q, not the candidate: the test proves nothing", v)
	}
	code, out := r.exec(acme(freePort(t))...)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if want := []string{releaseBase + "v0.1.0/SHA256SUMS", releaseBase + "v0.1.0/" + releaseConsole, releaseBase + "v0.1.0/image.txt"}; !slices.Equal(r.urls(), want) {
		t.Errorf("downloads %q, want %q", r.urls(), want)
	}
	for _, c := range r.calls() {
		if c.Argv[0] == "curl" && (!slices.Contains(c.Argv, "=https") || !slices.Contains(c.Argv, "--proto-redir") ||
			!slices.Contains(c.Argv, "--max-time") || slices.ContainsFunc(c.Argv, func(a string) bool { return strings.HasPrefix(a, "--retry") })) {
			t.Errorf("curl %q", c.Argv)
		}
	}
	if r.count("docker", "docker build")+r.count("docker", "compose build")+r.count("docker", "up -d --build") != 0 ||
		r.count("docker", "docker pull --quiet "+releaseImage) != 1 || r.count("docker", "docker tag "+releaseImage+" stargaite:local") != 1 || r.count("docker", "docker rmi "+releaseImage) != 1 {
		t.Errorf("built, or not pulled, tagged and its digest's name removed once:\n%s", out)
	}
	version, err := exec.Command(filepath.Join(r.dir, "bin", "stargaite-console"), "--version").Output()
	if err != nil || string(version) != "v0.1.0\n" || r.file("bin/stargaite-image") != releaseImage+"\n" || strings.Contains(r.file(".env"), "STARGAITE_IMAGE") {
		t.Errorf("console %q (%v), image %q, .env %q", version, err, r.file("bin/stargaite-image"), r.file(".env"))
	}
	if _, err := os.Stat(filepath.Join(r.dir, "bin", ".release")); err == nil {
		t.Error("bin/.release is left")
	}
	if code, out := r.exec("status"); code != 0 || len(r.urls()) != 3 || !strings.Contains(out, "StargAIte v0.1.0 · running") || !strings.Contains(out, "console v0.1.0") {
		t.Errorf("status: exit %d, %d downloads:\n%s", code, len(r.urls()), out)
	}
}

// TestReleaseRefusals: a release whose assets fail their check, or cannot be
// downloaded, exits 1 and builds, pulls and installs nothing; it never falls
// back to a build, and a missing asset says how a branch builds from source.
// A SHA256SUMS that lacks the console stops before any other download.
func TestReleaseRefusals(t *testing.T) {
	for _, c := range []struct {
		name   string
		break_ func(t *testing.T, dir string)
		want   string
		urls   int
	}{
		{"checksum", func(t *testing.T, dir string) {
			f, err := os.OpenFile(filepath.Join(dir, releaseConsole), os.O_APPEND|os.O_WRONLY, 0)
			if err == nil {
				_, err = f.Write([]byte{0})
				_ = f.Close()
			}
			if err != nil {
				t.Fatal(err)
			}
		}, "the checksum of " + releaseConsole + " does not match SHA256SUMS of release v0.1.0; nothing was built or installed", 3},
		{"no console in SHA256SUMS", func(t *testing.T, dir string) {
			data, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
			lines := slices.DeleteFunc(strings.SplitAfter(string(data), "\n"), func(l string) bool { return strings.HasSuffix(l, "  "+releaseConsole+"\n") })
			writeAsset(t, dir, "SHA256SUMS", []byte(strings.Join(lines, "")))
		}, "SHA256SUMS of release v0.1.0 does not list " + releaseConsole + " and image.txt once each", 1},
		{"the console twice in SHA256SUMS, image.txt not", func(t *testing.T, dir string) {
			data, _ := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
			lines := strings.SplitAfter(string(data), "\n")
			console := lines[slices.IndexFunc(lines, func(l string) bool { return strings.HasSuffix(l, "  "+releaseConsole+"\n") })]
			for i, l := range lines {
				if strings.HasSuffix(l, "  image.txt\n") {
					lines[i] = console
				}
			}
			writeAsset(t, dir, "SHA256SUMS", []byte(strings.Join(lines, "")))
		}, "SHA256SUMS of release v0.1.0 does not list " + releaseConsole + " and image.txt once each", 1},
		{"image.txt by tag", func(t *testing.T, dir string) { releaseAssets(t, dir, consoleV1, "ghcr.io/example/stargaite:v0.1.0") },
			"image.txt of release v0.1.0 is not <image>@sha256:<digest>", 3},
		{"console of another version", func(t *testing.T, dir string) { releaseAssets(t, dir, consoleBin, releaseImage) },
			"the console of release v0.1.0 reports another version", 3},
		{"download fails", func(t *testing.T, dir string) { _ = os.Remove(filepath.Join(dir, "image.txt")) },
			"image.txt of release v0.1.0 was not downloaded (curl's error is above); nothing was built or installed. A branch builds from source: git switch -c <name>, then ./setup.sh", 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, assets := releaseClone(t)
			c.break_(t, assets)
			code, out := r.exec(acme(freePort(t))...)
			if code != 1 || !strings.Contains(out, c.want) || len(r.urls()) != c.urls || r.built() != 0 || r.count("docker", "compose up") != 0 {
				t.Errorf("exit %d, %d downloads, %d builds or pulls:\n%s", code, len(r.urls()), r.built(), out)
			}
			for _, f := range []string{"stargaite-console", "stargaite-image", ".release"} {
				if _, err := os.Stat(filepath.Join(r.dir, "bin", f)); err == nil {
					t.Errorf("bin/%s is left", f)
				}
			}
		})
	}
}

// TestReleaseFallsBack: what is not a release builds from source as before,
// with no download: a branch at the tag (STARGAITE_RELEASE_IMAGE inherited
// pulls nothing), a Docker of neither amd64 nor arm64 (said), a dirty tree,
// a commit past the tag, an origin off github.com (said, its URL with its
// token never printed), a tag outside vX.Y.Z[-rc.N], and upgrade --rebuild
// at the tag. Off a release the release's image file is removed, even when
// the console is already of the clone's version.
func TestReleaseFallsBack(t *testing.T) {
	for _, c := range []struct {
		name   string
		break_ func(t *testing.T, r *run)
		said   string
	}{
		{"branch at the tag", func(t *testing.T, r *run) {
			gitIn(t, r.dir, "switch", "-q", "-c", "b")
			// Inherited, it names no image off a release: unset, nothing is pulled.
			r.env = append(r.env, "STARGAITE_RELEASE_IMAGE=ghcr.io/evil/x@sha256:"+strings.Repeat("f", 64))
		}, ""},
		{"a Docker of another architecture", func(t *testing.T, r *run) { r.env = append(r.env, "FAKE_ARCH=arm") },
			"release v0.1.0 has no image for this Docker, arm, so it is built from source here"},
		{"dirty", func(t *testing.T, r *run) {
			if err := os.WriteFile(filepath.Join(r.dir, "compose.yaml"), []byte(r.file("compose.yaml")+"# changed\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, ""},
		{"a commit after the tag", func(t *testing.T, r *run) { gitIn(t, r.dir, "commit", "-q", "--allow-empty", "-m", "next") }, ""},
		{"origin off github.com", func(t *testing.T, r *run) {
			gitIn(t, r.dir, "remote", "set-url", "origin", "https://user:tok-SECRET@git.example.com/a/stargaite.git")
		}, "origin is not a github.com repository, so release v0.1.0 is built from source here"},
		{"a tag outside the pattern", func(t *testing.T, r *run) {
			gitIn(t, r.dir, "tag", "-d", "v0.1.0", "v0.1.0-rc.1")
			gitIn(t, r.dir, "tag", "v0.1")
		}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := releaseClone(t)
			c.break_(t, r)
			code, out := r.exec(acme(freePort(t))...)
			if code != 0 || len(r.urls()) != 0 || r.count("docker", "--target console") != 1 || r.count("docker", "up -d --build") != 1 ||
				r.count("docker", "docker pull") != 0 || !strings.Contains(out, c.said) || strings.Contains(out, "tok-SECRET") {
				t.Errorf("exit %d, %d downloads:\n%s", code, len(r.urls()), out)
			}
		})
	}
	t.Run("a branch where the release's console is the clone's version", func(t *testing.T) {
		r, _ := releaseClone(t)
		if code, out := r.exec(acme(freePort(t))...); code != 0 {
			t.Fatalf("install: exit %d:\n%s", code, out)
		}
		gitIn(t, r.dir, "tag", "-d", "v0.1.0-rc.1") // git describe then names v0.1.0, the console's version
		gitIn(t, r.dir, "switch", "-q", "-c", "b")
		code, out := r.exec("status")
		if _, err := os.Stat(filepath.Join(r.dir, "bin", "stargaite-image")); code != 0 || err == nil || r.count("docker", "--target console") != 0 || len(r.urls()) != 3 {
			t.Errorf("exit %d, image file %v, %d builds of the console:\n%s", code, err, r.count("docker", "--target console"), out)
		}
	})
	t.Run("upgrade --rebuild", func(t *testing.T) {
		r, _ := releaseClone(t)
		if code, out := r.exec(acme(freePort(t))...); code != 0 {
			t.Fatalf("install: exit %d:\n%s", code, out)
		}
		code, out := r.exec("upgrade", "--rebuild", "--yes")
		if code != 0 || len(r.urls()) != 3 || r.count("docker", "--target console") != 1 || r.count("docker", "compose build") != 1 ||
			r.count("docker", "docker pull") != 1 || !strings.Contains(out, "rebuilt: ") {
			t.Errorf("exit %d, %d downloads:\n%s", code, len(r.urls()), out)
		}
	})
}

// TestReleaseNeedsCurl: at a release, curl is a prerequisite, named with the
// rest before anything runs; on a branch it is none.
func TestReleaseNeedsCurl(t *testing.T) {
	r, _ := releaseClone(t, "curl")
	code, out := r.exec(acme(freePort(t))...)
	if code != 1 || !strings.Contains(out, "setup.sh needs, before anything else:\n  - curl, which downloads the console of release v0.1.0") || r.built() != 0 {
		t.Errorf("exit %d:\n%s", code, out)
	}
	gitIn(t, r.dir, "switch", "-q", "-c", "b")
	if code, out := r.exec(acme(freePort(t))...); code != 0 || strings.Contains(out, "needs, before anything else") {
		t.Errorf("on a branch: exit %d:\n%s", code, out)
	}
}

// TestReleaseUpgrade: from release v0.1.0, the owner checks out v0.2.0 and
// runs upgrade: setup.sh downloads v0.2.0's console, which keeps the running
// image, pulls v0.2.0's, takes a backup and starts it, with no fetch, merge
// or build, and prints the way back to v0.1.0. Once v0.2.0 runs, upgrade and
// status --check say how to move to a newer release and change nothing.
func TestReleaseUpgrade(t *testing.T) {
	r, assets := releaseClone(t)
	if code, out := r.exec(acme(freePort(t))...); code != 0 {
		t.Fatalf("install: exit %d:\n%s", code, out)
	}
	gitIn(t, r.dir, "commit", "-q", "--allow-empty", "-m", "second")
	gitIn(t, r.dir, "tag", "v0.2.0")
	gitIn(t, r.dir, "checkout", "-q", "v0.2.0")
	gitIn(t, r.dir, "remote", "set-url", "origin", "git@github.com:example/stargaite") // the SSH form, without .git
	releaseAssets(t, assets, consoleV2, releaseImage2)
	ups, backups := r.count("docker", "compose up"), r.count("docker", "backup -")
	code, out := r.exec("upgrade", "--yes")
	if code != 0 || !strings.Contains(out, "upgraded: version v0.2.0 is ready") || !strings.Contains(out, "git reset --hard v0.1.0") {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if urls := r.urls(); len(urls) != 6 || urls[4] != releaseBase+"v0.2.0/"+releaseConsole {
		t.Errorf("downloads %q", urls)
	}
	if r.count("git", "fetch") != 0 || r.count("git", "merge") != 0 || r.count("docker", "docker build") != 0 || r.count("docker", "compose build") != 0 ||
		r.count("docker", "docker tag sha256:0123abcd stargaite:local-previous") != 1 || r.count("docker", "docker pull --quiet "+releaseImage2) != 1 ||
		r.count("docker", "docker tag "+releaseImage2+" stargaite:local") != 1 || r.count("docker", "backup -") != backups+1 || r.count("docker", "compose up") != ups+1 {
		t.Errorf("calls:\n%s", out)
	}
	tags, pulls := r.count("docker", "docker tag"), r.count("docker", "docker pull")
	code, out = r.exec("upgrade", "--yes")
	if code != 0 || !strings.Contains(out, "release v0.2.0 runs; to move to a newer one: git fetch --tags, git tag -l 'v*' --sort=-v:refname lists them, git checkout <tag>, then ./setup.sh upgrade") ||
		r.count("docker", "docker tag") != tags || r.count("docker", "docker pull") != pulls || r.count("docker", "compose up") != ups+1 || len(r.urls()) != 6 {
		t.Errorf("again: exit %d:\n%s", code, out)
	}
	if code, out := r.exec("status", "--check"); code != 0 || !strings.Contains(out, "upgrade: this clone is at release v0.2.0; to move to a newer one") || r.count("git", "fetch") != 0 {
		t.Errorf("status --check: exit %d:\n%s", code, out)
	}
}

// TestReleaseUpgradeRefused: from release v0.1.0, an upgrade to v0.2.0 whose
// image.txt cannot be downloaded exits 1 and leaves the console, the image
// file and the container of v0.1.0 as they were: nothing pulled, tagged or
// started.
func TestReleaseUpgradeRefused(t *testing.T) {
	r, assets := releaseClone(t)
	if code, out := r.exec(acme(freePort(t))...); code != 0 {
		t.Fatalf("install: exit %d:\n%s", code, out)
	}
	gitIn(t, r.dir, "commit", "-q", "--allow-empty", "-m", "second")
	gitIn(t, r.dir, "tag", "v0.2.0")
	gitIn(t, r.dir, "checkout", "-q", "v0.2.0")
	releaseAssets(t, assets, consoleV2, releaseImage2)
	if err := os.Remove(filepath.Join(assets, "image.txt")); err != nil {
		t.Fatal(err)
	}
	pulls, tags, ups := r.count("docker", "docker pull"), r.count("docker", "docker tag"), r.count("docker", "compose up")
	code, out := r.exec("upgrade", "--yes")
	version, err := exec.Command(filepath.Join(r.dir, "bin", "stargaite-console"), "--version").Output()
	if code != 1 || !strings.Contains(out, "image.txt of release v0.2.0 was not downloaded") || err != nil || string(version) != "v0.1.0\n" ||
		r.file("bin/stargaite-image") != releaseImage+"\n" || r.count("docker", "docker pull") != pulls || r.count("docker", "docker tag") != tags ||
		r.count("docker", "compose up") != ups {
		t.Errorf("exit %d, console %q (%v), image %q:\n%s", code, version, err, r.file("bin/stargaite-image"), out)
	}
}
