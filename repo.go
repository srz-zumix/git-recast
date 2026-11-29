package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type repo struct {
	root, gitDir, commonDir string
}

type head struct {
	OID, Branch string
}

type replacement struct {
	OID, Old, New string
}

type state struct {
	Worktree string
	Original head
	Allowed  []head
	RefsOnly bool
	Changes  []replacement
}

func chomp(s string) string { return strings.TrimSuffix(s, "\n") }

func openRepo() (repo, error) {
	for _, name := range strings.Fields(`GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE
		GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_NAMESPACE
		GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_QUARANTINE_PATH GIT_GRAFT_FILE
		GIT_IMPLICIT_WORK_TREE GIT_SHALLOW_FILE`) {
		if _, ok := os.LookupEnv(name); ok {
			return repo{}, fmt.Errorf("unset %s before running git recast", name)
		}
	}
	var r repo
	root, err := r.git("rev-parse", "--show-toplevel")
	if err != nil {
		return r, err
	}
	r.root = chomp(root)
	gitDir, err := r.git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return r, err
	}
	commonDir, err := r.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return r, err
	}
	r.gitDir, r.commonDir = chomp(gitDir), chomp(commonDir)
	return r, nil
}

func (r repo) git(args ...string) (string, error) { return r.gitInput(nil, args...) }

func (r repo) gitInput(input io.Reader, args ...string) (string, error) {
	options := []string{"--no-optional-locks", "-c", "core.hooksPath=" + os.DevNull,
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.ignoreStat=false",
		"-c", "core.useReplaceRefs=true"}
	cmd := exec.Command("git", append(options, args...)...)
	cmd.Dir, cmd.Stdin = r.root, input
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) != 0 {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", args[0], err)
	}
	return string(out), nil
}

func (r repo) lock() (func(), error) {
	path := filepath.Join(r.commonDir, "git-recast.lock")
	if err := os.Mkdir(path, 0700); err != nil {
		return nil, fmt.Errorf("cannot acquire repository-wide recast lock: %w", err)
	}
	return func() { _ = os.Remove(path) }, nil
}

func (r repo) statePath() string { return filepath.Join(r.commonDir, "git-recast-state.json") }

func (r repo) save(s state) error {
	f, err := os.CreateTemp(r.commonDir, "git-recast-state-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), r.statePath())
}

func (r repo) head() (head, error) {
	oid, err := r.git("rev-parse", "--verify", "HEAD")
	if err != nil {
		return head{}, err
	}
	ref, err := r.git("symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return head{}, err
		}
	}
	return head{OID: chomp(oid), Branch: chomp(ref)}, nil
}

func (r repo) requireHead(allowed ...head) error {
	current, err := r.head()
	if err != nil {
		return err
	}
	for _, h := range allowed {
		if current == h {
			return nil
		}
	}
	return fmt.Errorf("HEAD changed unexpectedly (%s %s); refusing to switch commits", current.Branch, current.OID)
}

func (r repo) idle() error {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "REBASE_HEAD",
		"rebase-merge", "rebase-apply", "sequencer", "BISECT_START"} {
		if _, err := os.Lstat(filepath.Join(r.gitDir, name)); !os.IsNotExist(err) {
			if err != nil {
				return err
			}
			return fmt.Errorf("a Git operation is in progress (%s)", name)
		}
	}
	return nil
}

func (r repo) clean() error {
	if err := r.idle(); err != nil {
		return err
	}
	index, err := r.git("ls-files", "-v", "--stage", "-z")
	if err != nil {
		return err
	}
	for _, entry := range strings.Split(index, "\x00") {
		if entry != "" && (!strings.HasPrefix(entry, "H ") || strings.HasPrefix(entry, "H 160000 ")) {
			return errors.New("index contains special entries (e.g. submodules, skip-worktree, or assume-unchanged)")
		}
	}
	status, err := r.git("status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored")
	if err != nil {
		return err
	}
	if status != "" {
		return errors.New("index and worktree must be clean, including untracked and ignored files; save them outside the worktree or stash them first")
	}
	return nil
}

func (r repo) checkout(s *state, next head) error {
	current, err := r.head()
	if err != nil {
		return err
	}
	if err := r.requireHead(s.Allowed...); err != nil {
		return err
	}
	if err := r.clean(); err != nil {
		return err
	}
	s.Allowed = []head{current, next}
	if err := r.save(*s); err != nil {
		return err
	}
	if _, err := r.git("checkout", "--detach", "--no-overwrite-ignore", next.OID); err != nil {
		return err
	}
	s.Allowed = []head{next}
	return r.save(*s)
}

func (r repo) returnWorktree(s *state) error {
	if err := r.requireHead(s.Allowed...); err != nil {
		return err
	}
	current, err := r.head()
	if err != nil {
		return err
	}
	if current == s.Original {
		return r.clean()
	}
	if s.Original.Branch != "" {
		oid, err := r.git("rev-parse", "--verify", s.Original.Branch)
		if err != nil || chomp(oid) != s.Original.OID {
			return fmt.Errorf("original branch %s moved or disappeared; refusing to reattach HEAD", s.Original.Branch)
		}
	}
	if err := r.checkout(s, head{OID: s.Original.OID}); err != nil {
		return err
	}
	if s.Original.Branch != "" {
		s.Allowed = append(s.Allowed, s.Original)
		if err := r.save(*s); err != nil {
			return err
		}
		if _, err := r.git("symbolic-ref", "HEAD", s.Original.Branch); err != nil {
			return err
		}
	}
	return r.clean()
}

func (r repo) replaceRefs() (map[string]string, error) {
	out, err := r.git("for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/replace/")
	if err != nil {
		return nil, err
	}
	refs := make(map[string]string)
	for _, line := range strings.Split(chomp(out), "\n") {
		if line == "" {
			continue
		}
		fields := strings.SplitN(line, " ", 3)
		if len(fields) != 3 || fields[2] != "" {
			return nil, fmt.Errorf("unsupported replace ref: %q", line)
		}
		refs[strings.TrimPrefix(fields[0], "refs/replace/")] = fields[1]
	}
	return refs, nil
}

func isOID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

func (r repo) updateReplacements(changes []replacement) error {
	if len(changes) == 0 {
		return nil
	}
	var input strings.Builder
	for _, change := range changes {
		if !isOID(change.OID) || (change.New != "" && !isOID(change.New)) ||
			(change.Old != "" && !isOID(change.Old)) {
			return errors.New("invalid object ID in replace transaction")
		}
		ref := "refs/replace/" + change.OID
		switch {
		case change.New == "":
			fmt.Fprintf(&input, "delete %s %s\n", ref, change.Old)
		case change.Old == "":
			fmt.Fprintf(&input, "create %s %s\n", ref, change.New)
		default:
			fmt.Fprintf(&input, "update %s %s %s\n", ref, change.New, change.Old)
		}
	}
	_, err := r.gitInput(strings.NewReader(input.String()), "update-ref", "--no-deref", "--stdin")
	return err
}

func (r repo) restore() error {
	raw, err := os.ReadFile(r.statePath())
	if os.IsNotExist(err) {
		return errors.New("no recast session to restore")
	}
	if err != nil {
		return err
	}
	var s state
	if err := json.Unmarshal(raw, &s); err != nil {
		return err
	}
	if s.Worktree != r.gitDir {
		return errors.New("run git recast restore from the original worktree")
	}
	if !s.RefsOnly {
		if err := r.returnWorktree(&s); err != nil {
			return err
		}
	} else if len(s.Changes) != 0 {
		refs, err := r.replaceRefs()
		if err != nil {
			return err
		}
		var undo []replacement
		for _, change := range s.Changes {
			switch refs[change.OID] {
			case change.Old:
				// Publication did not happen, or this ref is already restored.
			case change.New:
				undo = append(undo, replacement{OID: change.OID, Old: change.New, New: change.Old})
			default:
				return fmt.Errorf("refs/replace/%s was modified outside recast; refusing to overwrite it", change.OID)
			}
		}
		if err := r.updateReplacements(undo); err != nil {
			return err
		}
	}
	if err := os.Remove(r.statePath()); err != nil {
		return err
	}
	fmt.Println("Restored pre-recast state.")
	return nil
}
