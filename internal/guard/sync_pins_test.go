package guard

// TestSyncDependabotPins runs scripts/sync-dependabot-pins.sh on a copy of the
// pin files after a Dependabot-style update (a new golang image, a new digest
// for another image and a new action release) and checks that every record
// the pin and workflow tests compare follows.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestSyncDependabotPins(t *testing.T) {
	for _, tool := range []string{"git", "bash", "awk", "sed"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not installed", tool)
		}
	}
	dir := t.TempDir()
	files := []string{"Dockerfile", "go.mod", "PINS.md", "README.md", "scripts/go.sh", "scripts/ci.sh", "scripts/sync-dependabot-pins.sh"}
	workflows, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	if err != nil || len(workflows) == 0 {
		t.Fatalf("workflows: %v %v", workflows, err)
	}
	for _, w := range workflows {
		files = append(files, filepath.Join(".github/workflows", filepath.Base(w)))
	}
	for _, rel := range files {
		info, err := os.Stat(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, filepath.Dir(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(readRoot(t, rel)), info.Mode().Perm()); err != nil {
			t.Fatal(err)
		}
	}
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", name, args, err, out)
		}
		return string(out)
	}
	run("git", "init", "-q")
	run("git", "add", "-A")
	run("git", "commit", "-qm", "base")

	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write := func(rel, s string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// the Dependabot side: the Dockerfile and one workflow change
	docker := read("Dockerfile")
	golangRef := regexp.MustCompile(`golang:(\d+\.\d+\.\d+)(-[a-z]+)@sha256:[0-9a-f]{64}`)
	m := golangRef.FindStringSubmatch(docker)
	if m == nil {
		t.Fatal("no golang image in the Dockerfile")
	}
	oldGo := m[1]
	newGo := oldGo + "9" // 1.27.5 -> 1.27.59: a version no file mentions yet
	newGolang := "golang:" + newGo + m[2] + "@sha256:" + strings.Repeat("1", 64)
	docker = strings.Replace(docker, m[0], newGolang, 1)
	debian := regexp.MustCompile(`(debian:[a-z0-9.-]+)@sha256:[0-9a-f]{64}`)
	dm := debian.FindStringSubmatch(docker)
	if dm == nil {
		t.Fatal("no debian image in the Dockerfile")
	}
	newDebian := dm[1] + "@sha256:" + strings.Repeat("2", 64)
	docker = strings.Replace(docker, dm[0], newDebian, 1)
	write("Dockerfile", docker)

	ci := read(".github/workflows/ci.yml")
	checkout := regexp.MustCompile(`actions/checkout@[0-9a-f]{40} # v[0-9.]+`)
	if !checkout.MatchString(ci) {
		t.Fatal("ci.yml has no pinned checkout")
	}
	newSHA := strings.Repeat("3", 40)
	for _, w := range workflows {
		rel := filepath.Join(".github/workflows", filepath.Base(w))
		write(rel, checkout.ReplaceAllString(read(rel), "actions/checkout@"+newSHA+" # v99.0.0"))
	}

	run("bash", "scripts/sync-dependabot-pins.sh", "HEAD")

	pins := read("PINS.md")
	for _, want := range []string{newGolang, newDebian, "| `actions/checkout` | `v99.0.0` | `" + newSHA + "` |", "toolchain go" + newGo, "Go " + newGo} {
		if !strings.Contains(pins, want) {
			t.Errorf("PINS.md lacks %q", want)
		}
	}
	if strings.Contains(pins, "toolchain go"+oldGo+"`") || strings.Contains(pins, m[0]) || strings.Contains(pins, dm[0]) {
		t.Error("PINS.md still names the old pins")
	}
	if goSh := read("scripts/go.sh"); !strings.Contains(goSh, newGolang) || strings.Contains(goSh, m[0]) {
		t.Errorf("scripts/go.sh does not run %s", newGolang)
	}
	if goMod := read("go.mod"); !strings.Contains(goMod, "toolchain go"+newGo+"\n") {
		t.Errorf("go.mod toolchain not moved to %s", newGo)
	}

	// a second run finds nothing to do
	before := run("git", "diff")
	run("bash", "scripts/sync-dependabot-pins.sh", "HEAD")
	if after := run("git", "diff"); after != before {
		t.Error("a second run changed the files again")
	}
}
