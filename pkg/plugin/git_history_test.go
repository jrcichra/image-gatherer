package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitRepo makes a repo with a merge in it and returns its path and a git runner.
func gitRepo(t *testing.T) (string, func(args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		git("add", name)
		git("commit", "-q", "-m", name)
	}
	git("init", "-q", "-b", "main")
	git("config", "uploadpack.allowFilter", "true")
	commit("a")
	commit("b")
	git("checkout", "-q", "-b", "side")
	commit("side")
	git("checkout", "-q", "main")
	commit("c")
	git("merge", "-q", "--no-ff", "-m", "merge", "side")
	commit("d")
	return dir, git
}

func TestCommitHashes(t *testing.T) {
	dir, git := gitRepo(t)
	all := strings.Fields(git("log", "--first-parent", "--format=%H", "main"))
	for _, tt := range []struct {
		name  string
		depth int
		want  []string
	}{
		{"stops at the depth", 2, all[:2]},
		{"walks first parents through a merge", 4, all[:4]},
		{"returns short history whole", 25, all},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := commitHashes(context.Background(), "file://"+dir, "main", nil, tt.depth)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
	if _, err := commitHashes(context.Background(), "file://"+dir, "nope", nil, 5); err == nil {
		t.Error("want an error for a missing branch")
	}
}
