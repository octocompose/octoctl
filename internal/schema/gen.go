//go:build ignore

package main

import (
	"bytes"
	"fmt"
	"os"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/format"
	"cuelang.org/go/encoding/json"
	"cuelang.org/go/encoding/jsonschema"
)

func main() {
	err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "generate compose.cue: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	data, err := os.ReadFile("v1/compose-spec.json")
	if err != nil {
		return err
	}

	expr, err := json.Extract("compose-spec.json", data)
	if err != nil {
		return err
	}

	ctx := cuecontext.New()
	schemaVal := ctx.BuildExpr(expr)
	err = schemaVal.Err()
	if err != nil {
		return err
	}

	file, err := jsonschema.Extract(schemaVal, &jsonschema.Config{
		PkgName: "v1",
		Roots:   []string{"#"},
		MapRef: func(loc jsonschema.SchemaLoc) (string, cue.Path, error) {
			if loc.IsLocal && len(loc.Path.Selectors()) == 0 {
				return "", cue.MakePath(cue.Def("ComposeSpec")), nil
			}
			return jsonschema.DefaultMapRef(loc)
		},
	})
	if err != nil {
		return err
	}

	formatted, err := format.Node(file)
	if err != nil {
		return err
	}

	var buf bytes.Buffer
	buf.WriteString("// Code generated from compose-spec.json by gen.go; DO NOT EDIT.\n\n")
	buf.Write(formatted)

	return os.WriteFile("v1/compose.cue", buf.Bytes(), 0o644)
}
