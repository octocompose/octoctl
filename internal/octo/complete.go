package octo

import (
	"context"
	"fmt"
	"strings"
)

// CompletionFiles returns -f flags for the last build, so that an engine can
// complete service names. Completion never renders.
func (e *Engine) CompletionFiles(target string) []string {
	res, err := e.lastBuild(target)
	if err != nil || res.ComposeFile == "" {
		return nil
	}
	var flags []string
	for _, f := range res.Files() {
		flags = append(flags, "-f", f)
	}

	return flags
}

// CompleteCobra asks an engine built with cobra to complete Args and writes the
// answer as token:description lines. argv is what precedes the Compose arguments.
func (e *Engine) CompleteCobra(ctx context.Context, target string, extraEnv []string, name string, argv ...string) error {
	args := e.Args
	word := ""
	if len(args) > 0 && strings.HasPrefix(args[len(args)-1], "-") {
		// The shells send the word being completed only if it is a flag.
		args, word = args[:len(args)-1], args[len(args)-1]
	}
	argv = append(argv, e.CompletionFiles(target)...)
	argv = append(argv, args...)
	argv = append(argv, word)

	out, err := ExecOutput(ctx, e.Cwd, extraEnv, name, argv...)
	if err != nil {
		return err
	}
	for line := range strings.Lines(string(out)) {
		line = strings.TrimRight(line, "\r\n")
		// The last line is cobra's directive, such as ":4".
		if line == "" || strings.HasPrefix(line, ":") || strings.HasPrefix(line, "_activeHelp_") {
			continue
		}
		token, description, described := strings.Cut(line, "\t")
		line = strings.ReplaceAll(token, ":", "\\:")
		if described {
			line += ":" + description
		}
		_, err = fmt.Fprintln(e.Out, line)
		if err != nil {
			return err
		}
	}

	return nil
}
