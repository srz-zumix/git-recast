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
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.ignoreStat=false"}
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

func (r repo) singleWorktree() error {
	list, err := r.git("worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	n := 0
	for _, field := range strings.Split(list, "\x00") {
		if strings.HasPrefix(field, "worktree ") {
			n++
		}
	}
	if n != 1 {
		return errors.New("linked worktrees are not supported: refs/replace is shared")
	}
	return nil
}

func (r repo) requireReplaceEnabled() error {
	value, err := r.git("config", "--type=bool", "--get", "core.useReplaceRefs")
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return err
		}
	}
	if chomp(value) == "false" {
		return errors.New("core.useReplaceRefs is disabled; enable it before running git recast")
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
	if err := r.requireHead(next); err != nil {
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
	return r.refs(replacePrefix)
}

func (r repo) refs(prefix string) (map[string]string, error) {
	out, err := r.git("for-each-ref", "--format=%(refname) %(objectname) %(symref)", prefix)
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
			return nil, fmt.Errorf("unsupported ref: %q", line)
		}
		refs[strings.TrimPrefix(fields[0], prefix)] = fields[1]
	}
	return refs, nil
}

func isOID(s string) bool {
	return (len(s) == 40 || len(s) == 64) && strings.Trim(s, "0123456789abcdef") == ""
}

const replacePrefix = "refs/replace/"
const backupPrefix = "refs/git-recast/backup/"

func addRefEdit(input *strings.Builder, prefix, oid, old, new string) error {
	if !isOID(oid) || (new != "" && !isOID(new)) || (old != "" && !isOID(old)) || (new == "" && old == "") {
		return errors.New("invalid object ID in replace transaction")
	}
	ref := prefix + oid
	switch {
	case new == "":
		fmt.Fprintf(input, "delete %s %s\n", ref, old)
	case old == "":
		fmt.Fprintf(input, "create %s %s\n", ref, new)
	default:
		fmt.Fprintf(input, "update %s %s %s\n", ref, new, old)
	}
	return nil
}

func (r repo) applyRefEdits(input *strings.Builder) error {
	if input.Len() == 0 {
		return nil
	}
	_, err := r.gitInput(strings.NewReader(input.String()), "update-ref", "--no-deref", "--stdin")
	return err
}

func (r repo) publish(changes []replacement) error {
	var input strings.Builder
	for _, change := range changes {
		if err := addRefEdit(&input, replacePrefix, change.OID, change.Old, change.New); err != nil {
			return err
		}
		if change.Old != "" {
			// Keep the previous replacement reachable even if Git prunes objects.
			if err := addRefEdit(&input, backupPrefix, change.OID, "", change.Old); err != nil {
				return err
			}
		}
	}
	return r.applyRefEdits(&input)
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
		if err := r.singleWorktree(); err != nil {
			return err
		}
		if err := r.requireReplaceEnabled(); err != nil {
			return err
		}
		if err := r.returnWorktree(&s); err != nil {
			return err
		}
	} else if len(s.Changes) != 0 {
		refs, err := r.replaceRefs()
		if err != nil {
			return err
		}
		backups, err := r.refs(backupPrefix)
		if err != nil {
			return err
		}
		var undo strings.Builder
		for _, change := range s.Changes {
			switch refs[change.OID] {
			case change.Old:
				// Publication did not happen, or this ref is already restored.
			case change.New:
				if err := addRefEdit(&undo, replacePrefix, change.OID, change.New, change.Old); err != nil {
					return err
				}
			default:
				return fmt.Errorf("refs/replace/%s was modified outside recast; refusing to overwrite it", change.OID)
			}
			if backup := backups[change.OID]; backup != "" {
				if backup != change.Old {
					return fmt.Errorf("%s%s was modified outside recast; refusing to overwrite it", backupPrefix, change.OID)
				}
				if err := addRefEdit(&undo, backupPrefix, change.OID, backup, ""); err != nil {
					return err
				}
			}
		}
		if err := r.applyRefEdits(&undo); err != nil {
			return err
		}
	}
	if err := os.Remove(r.statePath()); err != nil {
		return err
	}
	fmt.Println("Restored pre-recast state.")
	return nil
}
