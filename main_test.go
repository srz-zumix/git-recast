package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func testRepo(t *testing.T) (git func(...string) string, write func(string, string)) {
	t.Helper()
	for _, binary := range []string{"git", "sh"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s not installed", binary)
		}
	}
	dir := t.TempDir()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(cwd); err != nil {
			t.Error(err)
		}
	})
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	git = func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSuffix(string(out), "\n")
	}
	write = func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0644); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "--initial-branch=main")
	git("config", "user.name", "Test")
	git("config", "user.email", "test@example.com")
	git("commit", "--allow-empty", "-m", "base")
	write("middle", "middle\n")
	git("add", "middle")
	git("commit", "-m", "middle")
	write("tip", "tip\n")
	git("add", "tip")
	git("commit", "-m", "tip")
	return git, write
}

func checkRun(t *testing.T, want string, args ...string) {
	t.Helper()
	err := run(context.Background(), args)
	if (want == "" && err != nil) || (want != "" && (err == nil || !strings.Contains(err.Error(), want))) {
		t.Fatalf("run(%q) = %v; wanted %q", args, err, want)
	}
}

func equal(t *testing.T, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCobraCompletion(t *testing.T) {
	for _, args := range [][]string{
		{"completion", "bash"},
		{"completion", "zsh"},
		{"completion", "fish"},
		{"completion", "powershell"},
		{"__complete", "HEAD...HE"},
		{"__complete", "HEAD", ""},
		{"__complete", "HEAD", "--", ""},
	} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			var out bytes.Buffer
			cmd := newRootCommand()
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			cmd.SetArgs(args)
			if err := cmd.ExecuteContext(context.Background()); err != nil {
				t.Fatal(err)
			}
			if args[0] == "completion" {
				if !strings.Contains(out.String(), "git-recast") {
					t.Fatalf("no completion script for %s", args[1])
				}
				return
			}
			var want string
			switch len(args) {
			case 2:
				want = "HEAD...HEAD\n"
			case 3:
				want = "--\n"
			}
			if got, _, ok := strings.Cut(out.String(), ":4\n"); !ok || got != want {
				t.Fatalf("completion output = %q, want %q followed by the no-file directive", out.String(), want)
			}
		})
	}
}

func TestRecastCompletionNamedRef(t *testing.T) {
	git, _ := testRepo(t)
	git("branch", "completion", "HEAD~")
	checkRun(t, "", "completion", "--", "sh", "-c", `test "$1" = --help`, "sh", "--help")
	checkRun(t, "", "restore")
}

func TestRecastDiffCherryPickAndRestore(t *testing.T) {
	git, _ := testRepo(t)
	parent, tip := git("rev-parse", "HEAD~"), git("rev-parse", "HEAD")
	checkRun(t, "", "HEAD~", "--", "sh", "-c", "printf 'formatted\\n' > middle")
	equal(t, git("rev-parse", "HEAD"), tip)
	equal(t, git("symbolic-ref", "HEAD"), "refs/heads/main")
	equal(t, git("show", "HEAD~:middle"), "formatted")
	equal(t, git("--no-replace-objects", "show", "HEAD~:middle"), "middle")
	equal(t, git("diff", "--name-only", "HEAD~", "HEAD"), "middle\ntip")
	git("checkout", "-b", "pick", "HEAD~2")
	git("cherry-pick", parent)
	equal(t, git("show", "HEAD:middle"), "formatted")
	checkRun(t, "", "restore")
	equal(t, git("symbolic-ref", "HEAD"), "refs/heads/pick")
	equal(t, git("rev-parse", "main"), tip)
	equal(t, git("show", parent+":middle"), "middle")
	equal(t, git("replace", "-l"), "")
}

func TestRecastRangeRestoresExistingReplaceAndKeepsNewChanges(t *testing.T) {
	git, write := testRepo(t)
	middle, tip := git("rev-parse", "HEAD~"), git("rev-parse", "HEAD")
	base := git("rev-parse", "HEAD~2")
	git("checkout", "--detach", middle)
	write("middle", "existing\n")
	git("commit", "--amend", "-am", "existing")
	previous := git("rev-parse", "HEAD")
	git("checkout", "main")
	git("replace", middle, previous)
	checkRun(t, "", "HEAD~2..HEAD", "--", "sh", "-c", `printf 'recast\n' >> middle`)
	equal(t, git("rev-parse", backupPrefix+middle), previous)
	equal(t, git("show", middle+":middle"), "existing\nrecast")
	equal(t, git("show", tip+":middle"), "middle\nrecast")
	equal(t, git("show", "-s", "--format=%P", tip), middle)
	equal(t, git("show", "-s", "--format=%P", middle), base)
	write("local", "new work\n")
	git("add", "local")
	write("local", "unstaged edit\n")
	diff := git("diff", "--", "local")
	checkRun(t, "", "restore")
	equal(t, git("rev-parse", "refs/replace/"+middle), previous)
	equal(t, git("for-each-ref", backupPrefix), "")
	equal(t, git("replace", "-l"), middle)
	equal(t, git("show", ":local"), "new work")
	equal(t, git("status", "--short"), "AM local")
	equal(t, git("diff", "--", "local"), diff)
}

func TestRecastRefusesUnsafeWorktrees(t *testing.T) {
	t.Run("ignored and staged", func(t *testing.T) {
		git, write := testRepo(t)
		write(".git/info/exclude", "ignored\n")
		write("ignored", "do not lose\n")
		checkRun(t, "must be clean", "HEAD~", "--", "false")
		if err := os.Remove("ignored"); err != nil {
			t.Fatal(err)
		}
		write("middle", "staged\n")
		git("add", "middle")
		checkRun(t, "must be clean", "HEAD~", "--", "false")
		equal(t, git("show", ":middle"), "staged")
		checkRun(t, "no recast session", "restore")
	})
	t.Run("hidden index changes", func(t *testing.T) {
		git, write := testRepo(t)
		git("update-index", "--assume-unchanged", "middle")
		write("middle", "keep hidden edit\n")
		checkRun(t, "special entries", "HEAD~", "--", "false")
	})
	t.Run("linked worktree", func(t *testing.T) {
		git, _ := testRepo(t)
		git("worktree", "add", "--detach", filepath.Join(t.TempDir(), "linked"))
		checkRun(t, "refs/replace is shared", "HEAD~", "--", "false")
	})
}

func TestRestoreAfterCommandFailurePreservesChanges(t *testing.T) {
	git, _ := testRepo(t)
	tip := git("rev-parse", "HEAD")
	checkRun(t, "command \"sh\" failed", "HEAD~2..HEAD", "--", "sh", "-c",
		`echo recast >> middle; if test -f tip; then echo keep > extra; exit 7; fi`)
	equal(t, git("replace", "-l"), "")
	checkRun(t, "must be clean", "restore")
	equal(t, git("status", "--short"), " M middle\n?? extra")
	git("stash", "push", "--include-untracked")
	checkRun(t, "", "restore")
	equal(t, git("symbolic-ref", "HEAD"), "refs/heads/main")
	equal(t, git("rev-parse", "HEAD"), tip)
	equal(t, git("status", "--short"), "")
	equal(t, git("show", "stash@{0}^3:extra"), "keep")
}

func TestRestoreAfterGitFailure(t *testing.T) {
	git, write := testRepo(t)
	tip := git("rev-parse", "HEAD")
	if err := os.MkdirAll(".git/refs/replace", 0755); err != nil {
		t.Fatal(err)
	}
	write(".git/refs/replace/"+tip+".lock", "")
	checkRun(t, "git update-ref", "HEAD~2..HEAD", "--", "sh", "-c", "echo recast >> middle")
	equal(t, git("replace", "-l"), "")
	equal(t, git("symbolic-ref", "HEAD"), "refs/heads/main")
	equal(t, git("status", "--short"), "")
	checkRun(t, "", "restore")
}

func TestRestoreAfterInterruptedRecast(t *testing.T) {
	git, _ := testRepo(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := run(ctx, []string{"HEAD~", "--", "sh", "-c", "exit 7"})
	if err == nil || !strings.Contains(err.Error(), "recast interrupted") {
		t.Fatalf("run returned %v; wanted interruption", err)
	}
	checkRun(t, "", "restore")
	equal(t, git("symbolic-ref", "HEAD"), "refs/heads/main")
	equal(t, git("replace", "-l"), "")
}

func TestRestoreRefusesExternalReplaceEdits(t *testing.T) {
	git, _ := testRepo(t)
	parent := git("rev-parse", "HEAD~")
	ref := replacePrefix + parent
	checkRun(t, "", "HEAD~", "--", "sh", "-c", "echo recast >> middle")
	recast := git("rev-parse", ref)
	external := git("rev-parse", "HEAD")
	git("update-ref", ref, external)
	checkRun(t, "modified outside recast", "restore")
	equal(t, git("rev-parse", ref), external)
	git("update-ref", ref, recast)
	checkRun(t, "", "restore")
	equal(t, git("replace", "-l"), "")
}
