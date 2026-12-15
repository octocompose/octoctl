package incus

import (
	"context"

	"github.com/octocompose/octoctl/internal/octo"
)

var _ octo.Backup = (*Operator)(nil)

// Create snapshots the target's data volumes via incus-compose backup create.
func (o *Operator) Create(ctx context.Context, target string, args ...string) error {
	return o.runBackup(ctx, target, "create", args...)
}

// Restore replaces the target's data volumes via incus-compose backup restore.
func (o *Operator) Restore(ctx context.Context, target string, args ...string) error {
	return o.runBackup(ctx, target, "restore", args...)
}

// List prints the target's backups via incus-compose backup list.
func (o *Operator) List(ctx context.Context, target string, args ...string) error {
	return o.runBackup(ctx, target, "list", args...)
}

// Verify checks a backup's restore points via incus-compose backup verify.
func (o *Operator) Verify(ctx context.Context, target string, args ...string) error {
	return o.runBackup(ctx, target, "verify", args...)
}

// Delete removes backups via incus-compose backup delete.
func (o *Operator) Delete(ctx context.Context, target string, args ...string) error {
	return o.runBackup(ctx, target, "delete", args...)
}

func (o *Operator) runBackup(ctx context.Context, target string, subcmd string, args ...string) error {
	composeFiles := o.eng.Files
	if len(composeFiles) == 0 {
		res, err := o.eng.EnsureRendered(ctx, target)
		if err != nil {
			return err
		}
		composeFiles = res.Files()
	}

	extraEnv, err := o.targetEnv(target)
	if err != nil {
		return err
	}

	argv := make([]string, 0, len(args)+2*len(composeFiles)+3)
	for _, f := range composeFiles {
		argv = append(argv, "-f", f)
	}
	if len(composeFiles) > 0 && !osEnvFlag(args) {
		argv = append(argv, "--os-env")
	}
	argv = append(argv, "backup", subcmd)
	argv = append(argv, args...)

	return o.eng.Exec(ctx, o.eng.Cwd, extraEnv, binName, argv...)
}
