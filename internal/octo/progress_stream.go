package octo

import (
	"io"
	"strings"

	"github.com/octocompose/octo/progress"
)

// SupportsJSONProgress reports whether a Compose command argv is non-interactive
// and safe to run with --progress=json piped into octo/progress.
func SupportsJSONProgress(args []string) bool {
	var subcmd string
	detached := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if arg == "--progress" || strings.HasPrefix(arg, "--progress=") {
			return false
		}
		if arg == "-d" || arg == "--detach" {
			detached = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if subcmd == "" {
			subcmd = arg
		}
	}

	switch subcmd {
	case "up":
		return detached
	case "down", "pull", "stop", "start", "restart", "rm":
		return true
	default:
		return false
	}
}

// StreamJSONProgress returns a line-buffered writer that decodes Docker Compose
// --progress=json NDJSON lines into p and forwards non-JSON lines as warnings.
func StreamJSONProgress(p progress.Processor, parentID string) io.Writer {
	return progress.StreamJSON(p, parentID)
}
