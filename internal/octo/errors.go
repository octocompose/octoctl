package octo

import "errors"

var (
	// ErrUnknownOperator reports an unrecognized operator name.
	ErrUnknownOperator = errors.New("unknown operator")
	// ErrNoOperator reports that no supported Compose engine is installed and reachable.
	ErrNoOperator = errors.New("no supported compose engine available")
	// ErrAmbiguousTarget reports that multiple target directories match with no explicit selection.
	ErrAmbiguousTarget = errors.New("multiple targets match")
	// ErrAmbiguousEngine reports that the project already exists on more than one engine.
	ErrAmbiguousEngine = errors.New("project exists on multiple engines")
	// ErrRemoteLocalFiles reports that a remote engine cannot access local bind-mounted build files.
	ErrRemoteLocalFiles = errors.New("remote engine cannot mount local build files")
	// ErrConflictingOperator reports mismatched operator names between --target and --operator.
	ErrConflictingOperator = errors.New("conflicting operator specification")
	// ErrConflictingTarget reports mismatched target names between leading and subcommand --target flags.
	ErrConflictingTarget = errors.New("conflicting target specification")
	// ErrTargetNotFound reports that no matching directory exists under octocompose/targets/.
	ErrTargetNotFound = errors.New("target not found")
	// ErrNoRenderStep reports that the engine has no render step wired in.
	ErrNoRenderStep = errors.New("no render step wired into the engine")
	// ErrNoBackupExtension reports that the selected operator does not support backups.
	ErrNoBackupExtension = errors.New("operator has no backup extension")
)
