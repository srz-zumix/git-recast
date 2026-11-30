package main

import (
	"errors"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
)

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:                "git-recast <commit|A..B> -- <command> [args...]",
		Short:              "Run a command on past Git commits without rewriting history",
		SilenceErrors:      true,
		SilenceUsage:       true,
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		ValidArgsFunction:  completeRecast,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
				return cmd.Help()
			}
			return errors.New("expected git recast <commit|A..B> -- <command> [args...]")
		},
	}
	root.AddCommand(&cobra.Command{
		Use:   "restore",
		Short: "Restore the current recast session",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return withRepo(repo.restore)
		},
	})
	return root
}

func completeRecast(cmd *cobra.Command, args []string, word string) ([]string, cobra.ShellCompDirective) {
	const directive = cobra.ShellCompDirectiveNoFileComp
	if len(args) == 1 && strings.HasPrefix("--", word) {
		return []string{"--"}, directive
	}
	if len(args) != 0 {
		return nil, directive
	}

	prefix := ""
	if i := strings.Index(word, ".."); i >= 0 {
		i += 2
		if i < len(word) && word[i] == '.' {
			i++
		}
		prefix = word[:i]
	}
	refs := []string{"HEAD"}
	out, err := exec.CommandContext(cmd.Context(), "git", "for-each-ref",
		"--format=%(refname:lstrip=2)", "refs/heads", "refs/tags", "refs/remotes").Output()
	if err == nil {
		refs = append(refs, strings.Fields(string(out))...)
	}
	var candidates []string
	for _, ref := range refs {
		if candidate := prefix + ref; strings.HasPrefix(candidate, word) {
			candidates = append(candidates, candidate)
		}
	}
	return candidates, directive
}
