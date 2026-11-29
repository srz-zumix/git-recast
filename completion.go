package main

import (
	"embed"
	"errors"
	"fmt"
	"io"
)

//go:embed completions/git-recast.bash completions/git-recast.zsh
var completions embed.FS

func writeCompletion(w io.Writer, args []string) error {
	if len(args) != 1 {
		return errors.New("usage: git recast completion <bash|zsh>")
	}
	switch args[0] {
	case "bash", "zsh":
	default:
		return fmt.Errorf("unsupported shell %q (expected bash or zsh)", args[0])
	}
	script, err := completions.ReadFile("completions/git-recast." + args[0])
	if err != nil {
		return err
	}
	_, err = w.Write(script)
	return err
}
