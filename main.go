package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
)

const usage = `Usage:
  git recast <commit|A..B> -- <command> [args...]
  git recast restore
  git recast completion <bash|zsh>`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "git-recast:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		fmt.Println(usage)
		return nil
	}
	if len(args) > 0 && args[0] == "completion" && (len(args) == 1 || args[1] != "--") {
		return writeCompletion(os.Stdout, args[1:])
	}
	restore := len(args) == 1 && args[0] == "restore"
	if !restore && (len(args) < 3 || args[1] != "--") {
		return errors.New(usage)
	}
	r, err := openRepo()
	if err != nil {
		return err
	}
	unlock, err := r.lock()
	if err != nil {
		return err
	}
	defer unlock()
	if restore {
		return r.restore()
	}
	return r.recast(ctx, args[0], args[2:])
}

func (r repo) recast(ctx context.Context, spec string, command []string) error {
	if _, err := os.Stat(r.statePath()); !os.IsNotExist(err) {
		if err != nil {
			return err
		}
		return errors.New("a recast session already exists; run git recast restore first")
	}
	if err := r.singleWorktree(); err != nil {
		return err
	}
	if err := r.requireReplaceEnabled(); err != nil {
		return err
	}
	if err := r.clean(); err != nil {
		return err
	}
	original, err := r.head()
	if err != nil {
		return err
	}
	targets, err := r.targets(spec)
	if err != nil {
		return err
	}
	for _, oid := range targets {
		tree, err := r.git("ls-tree", "-r", "-z", oid)
		if err != nil {
			return err
		}
		for _, entry := range strings.Split(tree, "\x00") {
			if strings.HasPrefix(entry, "160000 ") {
				return fmt.Errorf("commit %s contains a submodule", oid)
			}
		}
	}
	refs, err := r.replaceRefs()
	if err != nil {
		return err
	}
	backups, err := r.refs(backupPrefix)
	if err != nil {
		return err
	}
	if len(backups) != 0 {
		return fmt.Errorf("%s is already in use; refusing to overwrite backups", backupPrefix)
	}
	s := state{Worktree: r.gitDir, Original: original, Allowed: []head{original}}
	if err := r.save(s); err != nil {
		return err
	}
	if err := r.process(ctx, &s, targets, command, refs); err != nil {
		return fmt.Errorf("%w; run git recast restore to recover", err)
	}
	for _, change := range s.Changes {
		if change.OID == original.OID {
			fmt.Fprintln(os.Stderr, "warning: HEAD is replaced; Git can show the inverse recast as staged. Restore before committing on this checkout.")
			break
		}
	}
	fmt.Printf("Recast %d commit(s); updated %d replace ref(s).\n", len(targets), len(s.Changes))
	return nil
}

func (r repo) targets(spec string) ([]string, error) {
	if strings.Contains(spec, "..") {
		out, err := r.git("rev-list", "--topo-order", "--reverse", "--end-of-options", spec, "--")
		if err != nil {
			return nil, err
		}
		targets := strings.Fields(out)
		if len(targets) == 0 {
			return nil, errors.New("commit range is empty")
		}
		return targets, nil
	}
	oid, err := r.git("rev-parse", "--verify", "--end-of-options", spec+"^{commit}")
	if err != nil {
		return nil, err
	}
	return []string{chomp(oid)}, nil
}

func (r repo) process(ctx context.Context, s *state, targets, command []string, refs map[string]string) error {
	var changes []replacement
	for _, oid := range targets {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("recast interrupted: %w", err)
		}
		if err := r.checkout(s, head{OID: oid}); err != nil {
			return err
		}
		cmd := exec.Command(command[0], command[1:]...)
		cmd.Dir = r.root
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("command %q failed on %s: %w", command[0], oid, err)
		}
		// Wait for the editing command to exit before releasing the recovery lock.
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("recast interrupted: %w", err)
		}
		if err := r.requireHead(head{OID: oid}); err != nil {
			return err
		}
		if err := r.idle(); err != nil {
			return err
		}
		if _, err := r.git("add", "-A"); err != nil {
			return err
		}
		tree, err := r.git("write-tree")
		if err != nil {
			return err
		}
		oldTree, err := r.git("rev-parse", oid+"^{tree}")
		if err != nil {
			return err
		}
		if tree != oldTree {
			newOID, err := r.makeCommit(oid, chomp(tree))
			if err != nil {
				return err
			}
			next := head{OID: newOID}
			s.Allowed = []head{{OID: oid}, next}
			if err := r.save(*s); err != nil {
				return err
			}
			if refs[newOID] != "" {
				return fmt.Errorf("recast commit %s already has a replace ref", newOID)
			}
			// The index and files already contain the new tree.
			if _, err := r.git("update-ref", "--no-deref", "HEAD", newOID, oid); err != nil {
				return err
			}
			s.Allowed = []head{next}
			if err := r.save(*s); err != nil {
				return err
			}
			changes = append(changes, replacement{OID: oid, Old: refs[oid], New: newOID})
		}
		if err := r.clean(); err != nil {
			return fmt.Errorf("after processing %s: %w", oid, err)
		}
	}
	replaced := make(map[string]bool)
	for _, change := range changes {
		replaced[change.OID] = true
	}
	for _, change := range changes {
		if replaced[change.New] {
			return fmt.Errorf("recast commit %s would also be replaced", change.New)
		}
	}
	if err := r.returnWorktree(s); err != nil {
		return err
	}
	// After this checkpoint restore must not touch the user's HEAD, index or files.
	s.RefsOnly, s.Changes = true, changes
	if err := r.save(*s); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("recast interrupted: %w", err)
	}
	return r.publish(changes)
}

func (r repo) makeCommit(oid, tree string) (string, error) {
	raw, err := r.git("cat-file", "commit", oid)
	if err != nil {
		return "", err
	}
	headers, message, ok := strings.Cut(raw, "\n\n")
	if !ok || !strings.HasPrefix(headers, "tree ") {
		return "", fmt.Errorf("invalid commit object %s", oid)
	}
	lines := strings.Split(headers, "\n")
	var commit bytes.Buffer
	fmt.Fprintln(&commit, "tree "+tree)
	drop := false
	for _, line := range lines[1:] {
		if !strings.HasPrefix(line, " ") {
			// Signatures attest to the original object, not the rewritten tree.
			drop = strings.HasPrefix(line, "gpgsig ") || strings.HasPrefix(line, "gpgsig-sha256 ")
		}
		if !drop {
			fmt.Fprintln(&commit, line)
		}
	}
	// Identify the source so a rewritten tree cannot recreate the source commit
	// (e.g. when undoing the tree changes of a pre-existing replacement).
	fmt.Fprintln(&commit, "recast-original "+oid)
	fmt.Fprintln(&commit)
	commit.WriteString(message)
	out, err := r.gitInput(&commit, "hash-object", "-t", "commit", "-w", "--stdin")
	return chomp(out), err
}
