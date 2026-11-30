# git-recast

Run a formatter or any other file-transforming command on past commits and
inspect the results with ordinary Git commands. `git-recast` uses `git replace`
without rewriting the original commits or moving branch tips.

## Install

With Go 1.22 or later and Git installed, run `go install .` from this repository
and add Go's binary installation directory (`$(go env GOPATH)/bin` by default)
to your `PATH`.

### Shell completion

Use the Cobra-generated scripts to complete the standalone `git-recast`
command. Run `git-recast completion --help` for installation instructions for
Bash, Zsh, Fish, or PowerShell. For example, in Bash:

```bash
source <(git-recast completion bash)
```

## Usage

```sh
git recast HEAD~ -- gofmt -w main.go
git diff HEAD~ HEAD                   # compares the recast parent with HEAD
git recast restore

git recast main~3..main -- sh -c 'your-command'
git recast restore
```

Git resolves the commit or range using the existing replacement history.
Ranges run parent-first. The command runs directly, once per commit, from the
repository root with that commit checked out at detached HEAD. Use `sh -c`
explicitly for shell syntax. Use a trusted command that edits files but does not
change Git state. Tracked edits, deletions, and new non-ignored files become
part of the recast tree; unchanged trees do not get a new replacement.

On success, the original checkout is back in place before the replacement refs
are published. You can inspect a recast commit with `git show`, compare it with
`git diff`, or switch to another branch or a suitable base and `git cherry-pick`
the original commit ID to pick up the recast changes. If you recast `HEAD`
itself, `git status` can show the difference between the unchanged index and
the replacement tree as a staged inverse change. Restore before committing on
that checkout. Use `git --no-replace-objects status` to see the original
history's view.

## Safety and recovery

- Start with a clean index and worktree, including untracked and ignored
  files. Submodules, special index entries such as skip-worktree, and
  in-progress Git operations are not supported. Save local work before
  starting.
- Only one recast session can be active per repository. Starting a recast
  with linked worktrees is refused because replace refs are shared. Do not run
  other Git operations, edit files, or add worktrees while recast is running.
- Run `git recast restore` from the original worktree. After a successful
  recast it only removes or restores refs managed by the session, leaving
  subsequent file edits, staged changes, and branch switches alone. It refuses
  to overwrite a replace ref you changed to a different value.
- If an error leaves a detached checkout with changes, `restore` will not
  overwrite them. Inspect them, move them outside the worktree or save them
  (for example with `git stash push --all`), then retry `git recast restore`.
  The stash is not applied automatically.
- If the process was forcibly terminated and left `git-recast.lock` in the
  directory reported by `git rev-parse --git-common-dir`, remove that empty
  lock directory only after confirming the old process and its command have
  stopped. Then run `git recast restore`; keep `git-recast-state.json` until
  recovery finishes.

## Releasing

Release Drafter updates the GitHub release draft after changes land on `main`.
Push the draft's version tag (for example, `v0.1.0`) to run tests and have
GoReleaser upload and publish the Linux and macOS archives and `SHA256SUMS`.
