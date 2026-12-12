package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
)

// shellCompletionFlag is the marker urfave/cli appends to the command line
// being completed; it is unexported in urfave/cli v3, so it is repeated here.
const shellCompletionFlag = "--generate-shell-completion"

// completing reports whether args is a completion request.
func completing(args []string) bool {
	return len(args) > 0 && args[len(args)-1] == shellCompletionFlag
}

// completedWord returns the token the shell is completing, or "" when the
// request completes position 1.
func completedWord(args []string) string {
	if len(args) < 2 {
		return ""
	}
	return args[len(args)-2]
}

// complete answers a completion request without touching the engine.
func complete(ctx context.Context, eng *octo.Engine, flags globalFlags, rest []string, peelErr error) error {
	if peelErr == nil {
		return runOctoCLI(ctx, eng, flags, rest)
	}
	// The line stops at a leading flag, so its value is what is completed; the
	// peel error is the completion signal, not a failure to report.
	completeValue(eng, completedWord(eng.Args))
	return nil
}

// completeValue prints the value candidates for a flag word: target names for
// --target, operator names for --operator, the directories of the working
// directory for --project-directory. A word nothing knows prints nothing and
// leaves the shell to its own fallback.
func completeValue(eng *octo.Engine, word string) {
	switch word {
	case "-t", "--target":
		targets, err := octo.Targets(eng.Cwd)
		if err != nil {
			return // a completion answer is not the place to report a bad layout
		}
		for _, target := range targets {
			_, _ = fmt.Fprintln(eng.Out, target)
		}
	case "-o", "--operator":
		for _, op := range operator.All(eng) {
			_, _ = fmt.Fprintln(eng.Out, op.Name())
		}
	case "-P", "--project-directory":
		printDirectories(eng.Out, eng.Cwd)
	}
}

// printDirectories writes the directories of cwd to w, each with a trailing
// slash.
func printDirectories(w io.Writer, cwd string) {
	entries, err := os.ReadDir(cwd)
	if err != nil {
		return // a completion answer is not the place to report a bad layout
	}
	for _, entry := range entries {
		if entry.IsDir() {
			_, _ = fmt.Fprintln(w, entry.Name()+"/")
		}
	}
}

// completeCommand completes the value of a flag the command accepts, and
// defers to urfave for everything else - including the flag name itself.
func completeCommand(eng *octo.Engine) cli.ShellCompleteFunc {
	return func(ctx context.Context, cmd *cli.Command) {
		word := completedWord(eng.Args)
		name := strings.TrimLeft(word, "-")
		// --target/--operator are global to the octo namespace: urfave
		// applies the octo-level flags to every subcommand, so they offer
		// values wherever they parse.
		for _, f := range slices.Concat(cmd.Flags, cmd.VisiblePersistentFlags()) {
			if slices.Contains(f.Names(), name) {
				completeValue(eng, word)
				return
			}
		}
		cli.DefaultCompleteWithFlags(ctx, cmd)
	}
}

// configureCompletionCommand appends to the bash, zsh and fish scripts a
// rule that completes --project-directory natively: the request the scripts
// send drops the word being completed, so the CLI could not expand ~ or
// variables in it.
func configureCompletionCommand(cmd *cli.Command) {
	for _, shell := range cmd.Commands {
		switch shell.Name {
		case "bash":
			shell.Action = scriptTailAction(shell.Action, bashScriptTail)
		case "zsh":
			shell.Action = scriptTailAction(shell.Action, zshScriptTail)
		case "fish":
			shell.Action = scriptTailAction(shell.Action, fishScriptTail)
		}
	}
}

// scriptTailAction runs the stock action and appends to what it printed,
// with the root command's name in the tail.
func scriptTailAction(action cli.ActionFunc, tail string) cli.ActionFunc {
	return func(ctx context.Context, shellCmd *cli.Command) error {
		buf := bytes.Buffer{}

		root := shellCmd.Root()
		orig := root.Writer
		root.Writer = &buf

		err := action(ctx, shellCmd)

		root.Writer = orig
		if err != nil {
			return err
		}

		_, err = fmt.Fprintf(orig, "%s%s", buf.String(), fmt.Sprintf(tail, root.Name))

		return err
	}
}

const bashScriptTail = `
# --project-directory takes a path the request cannot carry: the word being
# completed is dropped, so the shell completes it natively.
eval "$(declare -f __%[1]s_bash_autocomplete | sed '1s/.*/__%[1]s_bash_autocomplete_cli ()/')"

__%[1]s_bash_autocomplete() {
  local prev="${COMP_WORDS[COMP_CWORD-1]}"
  case "${prev}" in
  -P|--project-directory)
    __%[1]s_init_completion -n "=:" || return
    if declare -F _filedir >/dev/null; then
      _filedir -d
    else
      COMPREPLY=($(compgen -d -- "${COMP_WORDS[COMP_CWORD]}"))
    fi
    return
    ;;
  esac

  __%[1]s_bash_autocomplete_cli
}
`

const zshScriptTail = `
# --project-directory takes a path the request cannot carry: the word being
# completed is dropped, so the shell completes it natively.
eval "$(functions _%[1]s | sed '1s/.*/_%[1]s_cli () {/')"

_%[1]s() {
	local prev="${words[-2]}"
	case "${prev}" in
	-P|--project-directory)
		_files -/
		return
		;;
	esac

	_%[1]s_cli
}
`

const fishScriptTail = `
# --project-directory takes a path the request cannot carry: the word being
# completed is dropped, so the shell completes it natively.
complete -c %[1]s -s P -x -a '(__fish_complete_directories)'
complete -c %[1]s -l project-directory -x -a '(__fish_complete_directories)'
`
