// Package schema embeds the OctoCompose and Compose Specification CUE schemas.
package schema

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/load"
)

//go:generate go run gen.go

// V1FS contains the embedded v1 CUE schema files and upstream compose-spec.json.
//
//go:embed v1/*.cue v1/compose-spec.json
var V1FS embed.FS

const v1ModuleCue = `module: "github.com/octocompose/octoctl/internal/schema"
language: {
	version: "v0.18.0"
}
`

// V1 builds and returns the embedded schema/v1 CUE package in ctx.
func V1(ctx *cue.Context) (cue.Value, error) {
	rootDir := filepath.Join(string(filepath.Separator), "octocompose-schema")
	pkgDir := filepath.Join(rootDir, "v1")

	overlay := map[string]load.Source{
		filepath.Join(rootDir, "cue.mod", "module.cue"): load.FromString(v1ModuleCue),
	}

	entries, err := fs.ReadDir(V1FS, "v1")
	if err != nil {
		return cue.Value{}, fmt.Errorf("reading embedded schema/v1: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() || path.Ext(entry.Name()) != ".cue" {
			continue
		}

		data, err := V1FS.ReadFile(path.Join("v1", entry.Name()))
		if err != nil {
			return cue.Value{}, fmt.Errorf("reading embedded %s: %w", entry.Name(), err)
		}

		overlay[filepath.Join(pkgDir, entry.Name())] = load.FromBytes(data)
	}

	insts := load.Instances([]string{"."}, &load.Config{
		Dir:        pkgDir,
		ModuleRoot: rootDir,
		Package:    "v1",
		Overlay:    overlay,
	})
	if len(insts) == 0 {
		return cue.Value{}, fmt.Errorf("loading embedded schema/v1: no instances found")
	}

	err = insts[0].Err
	if err != nil {
		return cue.Value{}, fmt.Errorf("loading embedded schema/v1: %w", err)
	}

	val := ctx.BuildInstance(insts[0])
	err = val.Err()
	if err != nil {
		return cue.Value{}, fmt.Errorf("building embedded schema/v1: %w", err)
	}

	return val, nil
}
