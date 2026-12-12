package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/urfave/cli/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/operator"
)

// shellCompletionFlag is the marker urfave/cli appends to the command line
// being completed; it is unexported in urfave/cli v3, so it is repeated here.
const shellCompletionFlag = "--generate-shell-completion"

// fishPathCompletion is appended to the emitted fish script. urfave registers
// with -f, which suppresses fish's filename completion for every position;
// a --project-directory value is the one position that wants it.
const fishPathCompletion = `
# -f above suppresses fish's filename completion for every position;
# a --project-directory value is the one position that wants it.
function __octoctl_project_directory_value
    set -l prev (commandline -opc)
    contains -- $prev[-1] -P --project-directory
end
complete -c octoctl -F -n __octoctl_project_directory_value
`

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
// --target, operator names for --operator. Other flags, including the path
// --project-directory, print nothing and leave the shell to its own fallback.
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
