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
	"github.com/octocompose/octoctl/internal/shared"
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

// complete answers a completion request: octoctl's own flags and commands itself,
// everything else by asking the engine.
func complete(ctx context.Context, eng *octo.Engine, flags globalFlags, rest []string, peelErr error) error {
	if peelErr == nil && len(rest) > 0 && rest[0] == "octo" {
		// The line continues past "octo": peel its leading global flags too,
		// so a value completed there (octo -P <TAB>) is answered and the
		// working directory follows a -P given after octo.
		post, rest2, postErr := peelFlags(rest[1:], globalFlags{})
		if post.projectDir != "" {
			dir := shared.ResolvePath(eng.Cwd, post.projectDir)
			info, statErr := os.Stat(dir) //nolint:gosec // -P is user-supplied by design; the stat is its validation
			if statErr != nil || !info.IsDir() {
				return nil //nolint:nilerr // a completion answer stays silent on a bad -P
			}
			eng.Cwd = dir
		}
		if postErr == nil {
			merged, mergeErr := mergeGlobalFlags(flags, post)
			if mergeErr == nil {
				return runOctoCLI(ctx, eng, merged, append([]string{"octo"}, rest2...))
			}
			return nil //nolint:nilerr // a completion answer does not report conflicts
		}
		// The line stops at a flag after "octo" whose value is completed; the
		// peel error is the completion signal, not a failure to report.
		completeValue(eng, completedWord(eng.Args))
		return nil //nolint:nilerr // the peel error is the completion signal
	}
	if peelErr == nil && rest[0] == "completion" {
		return runOctoCLI(ctx, eng, flags, rest)
	}
	if peelErr == nil {
		eng.Args = rest[:len(rest)-1]
		target, op, err := resolveForEngine(ctx, eng, flags.target, flags.operator, true)
		if err == nil {
			// An engine that cannot answer leaves the shell to its own fallback.
			_ = op.Complete(ctx, target)
		}
		if len(eng.Args) == 0 {
			_, _ = fmt.Fprintln(eng.Out, "octo:OctoCompose management commands")
		}
		return nil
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
		if cmd.Name == "octo" {
			// The global flags the root pipeline peels after "octo" are not
			// urfave flags, so offer them where they are valid: completing on
			// the octo command itself, in the same token:description format.
			// "version" is answered there as well, not by a subcommand.
			candidates := []string{"version:Print the octoctl version line"}
			if strings.HasPrefix(word, "-") {
				candidates = []string{
					"--project-directory:Specify an alternate working directory",
					"--version:Print the octoctl version line",
				}
			}
			for _, cand := range candidates {
				if strings.HasPrefix(cand, word) {
					_, _ = fmt.Fprintln(eng.Out, cand)
				}
			}
		}
		cli.DefaultCompleteWithFlags(ctx, cmd)
	}
}

// configureCompletionCommand appends to the bash, zsh and fish scripts rules
// that complete path arguments natively: the request the scripts send drops
// the word being completed, so the CLI could not expand ~ or variables in it.
// This covers --project-directory and the positional path arguments of the
// octo management commands (chart push/init/copy/package, secrets rekey,
// init's dir).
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
# Path arguments (--project-directory and positional path args) take a path
# the request cannot carry: the word being completed is dropped, so the shell
# completes them natively.
eval "$(declare -f __%[1]s_bash_autocomplete | sed '1s/.*/__%[1]s_bash_autocomplete_cli ()/')"

__%[1]s_complete_dir() {
  __%[1]s_init_completion -n "=:" || return
  if declare -F _filedir >/dev/null; then
    _filedir -d
  else
    COMPREPLY=($(compgen -d -- "${COMP_WORDS[COMP_CWORD]}"))
  fi
}

__%[1]s_bash_autocomplete() {
  local prev="${COMP_WORDS[COMP_CWORD-1]}"
  case "${prev}" in
  -P|--project-directory)
    __%[1]s_complete_dir
    return
    ;;
  esac

  # Positional path arguments of octo management commands. Word indices:
  # 0=octoctl, 1=octo, 2=group, 3=subcommand, 4=first positional.
  if [ "${COMP_WORDS[1]}" = "octo" ]; then
    case "${COMP_WORDS[2]} ${COMP_WORDS[3]}" in
    "chart push"|"chart init"|"chart package"|"chart copy")
      [ "$COMP_CWORD" -eq 4 ] && { __%[1]s_complete_dir; return; }
      ;;
    "secrets rekey")
      [ "$COMP_CWORD" -ge 4 ] && { __%[1]s_complete_dir; return; }
      ;;
    esac
    # octo init [<chart-ref> [dir]]: dir is the second positional (index 4).
    if [ "${COMP_WORDS[2]}" = "init" ] && [ "$COMP_CWORD" -eq 4 ]; then
      __%[1]s_complete_dir
      return
    fi
  fi

  __%[1]s_bash_autocomplete_cli
}
`

const zshScriptTail = `
# Path arguments (--project-directory and positional path args) take a path
# the request cannot carry: the word being completed is dropped, so the shell
# completes them natively.
eval "$(functions _%[1]s | sed '1s/.*/_%[1]s_cli () {/')"

_%[1]s() {
	local prev="${words[-2]}"
	case "${prev}" in
	-P|--project-directory)
		_files -/
		return
		;;
	esac

	# Positional path arguments of octo management commands. Word indices
	# (1-based): 1=octoctl, 2=octo, 3=group, 4=subcommand, 5=first positional.
	if [ "${words[2]}" = "octo" ]; then
		case "${words[3]} ${words[4]}" in
		"chart push"|"chart init"|"chart package"|"chart copy")
			[ "$CURRENT" -eq 5 ] && { _files -/; return; }
			;;
		"secrets rekey")
			[ "$CURRENT" -ge 5 ] && { _files -/; return; }
			;;
		esac
		# octo init [<chart-ref> [dir]]: dir is the second positional.
		if [ "${words[3]}" = "init" ] && [ "$CURRENT" -eq 5 ]; then
			_files -/
			return
		fi
	fi

	_%[1]s_cli
}
`

const fishScriptTail = `
# Path arguments (--project-directory and positional path args) take a path
# the request cannot carry: the word being completed is dropped, so the shell
# completes them natively.
complete -c %[1]s -s P -x -a '(__fish_complete_directories)'
complete -c %[1]s -l project-directory -x -a '(__fish_complete_directories)'

# Positional path arguments of octo management commands. Tokens before the
# cursor are filtered to non-flag words: group, subcommand, positionals.
function __%[1]s_path_arg
    set -l tokens (commandline -opc)
    if test (count $tokens) -lt 3; or test "$tokens[2]" != "octo"
        return 1
    end
    set -l args
    for t in $tokens[3..-1]
        if not string match -q -- '-*' $t
            set -a args $t
        end
    end
    if test (count $args) -eq 0
        return 1
    end
    switch $args[1]
        case chart
            if test (count $args) -eq 2
                switch $args[2]
                    case push init package copy
                        return 0
                end
            end
        case secrets
            if test (count $args) -ge 2; and test "$args[2]" = "rekey"
                return 0
            end
        case init
            # args: init [chart-ref] [dir]; dir (second positional) is a path.
            test (count $args) -eq 2
            return
    end
    return 1
end
complete -c %[1]s -n '__%[1]s_path_arg' -x -a '(__fish_complete_directories)'
`
