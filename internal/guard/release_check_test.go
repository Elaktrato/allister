package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestReleaseCheckTagMatchesChangelog runs scripts/release-check.sh --tag-only
// (the release workflow's gate) in a throwaway repository: the changelog of the
// tagged commit must start with the section of the version being released. A tag
// on an outdated main (v0.11.0 on the v0.9.0 commit, 2026-12-31) is on main too,
// so only the changelog tells that it would publish old code.
func TestReleaseCheckTagMatchesChangelog(t *testing.T) {
	for _, tool := range []string{"git", "bash"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not available: %v", tool, err)
		}
	}
	const intro = "# Changelog\n\nA new `## vX.Y.Z - YYYY-MM-DD` section per release.\n\n"
	const v9 = "## v0.9.0 - 2026-12-25\n\nAudiobooks.\n"
	tests := []struct {
		name, tag, changelog string
		want                 string // the error; empty: the tag is accepted
	}{
		{"newest section", "v0.11.0", intro + "## v0.11.0 - 2026-12-31\n\nNew.\n\n" + v9, ""},
		{"long changelog", "v0.11.0", intro + "## v0.11.0 - 2026-12-31\n\n" + strings.Repeat("- An entry.\n", 50000) + v9, ""},
		{"outdated commit", "v0.11.0", intro + v9, "starts with '## v0.9.0 - 2026-12-25'"},
		{"older version", "v0.9.0", intro + "## v0.11.0 - 2026-12-31\n\nNew.\n\n" + v9, "starts with '## v0.11.0 - 2026-12-31'"},
		{"entries still unreleased", "v0.11.0", intro + "## Unreleased\n\n- More.\n\n## v0.11.0 - 2026-12-31\n", "starts with '## Unreleased'"},
		{"longer version", "v0.1.0", intro + "## v0.1.01 - 2026-12-31\n", "starts with '## v0.1.01 - 2026-12-31'"},
		{"no sections", "v0.11.0", intro, "no version section"},
		{"release candidate", "v0.11.0-rc.1", intro + "## Unreleased\n\n- More.\n\n" + v9, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			write := func(rel, content string) {
				t.Helper()
				p := filepath.Join(dir, rel)
				if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			write("scripts/release-check.sh", readRoot(t, "scripts/release-check.sh"))
			write("CHANGELOG.md", tt.changelog)
			run := func(name string, args ...string) (string, error) {
				cmd := exec.CommandContext(t.Context(), name, args...)
				cmd.Dir = dir
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			for _, args := range [][]string{
				{"init", "-q", "-b", "main"},
				{"add", "."},
				{"-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "-q", "-m", "x"},
			} {
				if out, err := run("git", args...); err != nil {
					t.Fatalf("git %v: %v\n%s", args, err, out)
				}
			}
			out, err := run("bash", "scripts/release-check.sh", "--tag-only", tt.tag)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("%s refused: %v\n%s", tt.tag, err, out)
				}
				return
			}
			if err == nil {
				t.Fatalf("%s accepted, want an error with %q\n%s", tt.tag, tt.want, out)
			}
			if !strings.Contains(out, tt.want) {
				t.Errorf("error = %q, want it to contain %q", out, tt.want)
			}
		})
	}
}
