package initx

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/token"
	"go.yaml.in/yaml/v3"

	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
)

// collectValuePrompts walks the chart values schema, prompting for required
// fields; baseLevels is the extra nesting of the values block (2 under
// charts[0].values). commentAll emits every field commented without prompting.
// answers records the effective scalar value of every visited field (keyed by
// path without the "values." prefix) so @init(on="values.a.b") can gate
// prompting: a field whose "on" path was already answered with a value other
// than "true" is emitted commented instead of prompted.
func collectValuePrompts(eng *octo.Engine, val cue.Value, path []string, baseLevels int, format string, lines *[]string, commentAll bool, answers map[string]string) error {
	iter, err := val.Fields(cue.Optional(true))
	if err != nil {
		return err
	}

	indent := strings.Repeat("  ", baseLevels+len(path)+2)
	if format == "cue" {
		indent = strings.Repeat("\t", baseLevels+len(path)+2)
	}

	type field struct {
		name string
		fv   cue.Value
	}
	var fields []field
	for iter.Next() {
		fields = append(fields, field{name: iter.Selector().Unquoted(), fv: iter.Value()})
	}

	emit := func(f field) error {
		name := f.name
		fv := f.fv
		childPath := append(append([]string(nil), path...), name)
		label := "values." + strings.Join(childPath, ".")

		// @init(on="values.x.y") gates this field on an already-answered value.
		fieldCommentAll := commentAll
		dep, hasDep := initOnAttr(fv)
		if hasDep && !commentAll {
			v, answered := answers[strings.TrimPrefix(dep, "values.")]
			if answered && !strings.EqualFold(v, "true") {
				fieldCommentAll = true
			}
		}

		if fv.Kind() == cue.StructKind {
			var childLines []string
			err = collectValuePrompts(eng, fv, childPath, baseLevels, format, &childLines, fieldCommentAll, answers)
			if err != nil {
				return err
			}
			if len(childLines) == 0 {
				return nil
			}

			allCommented := true
			for _, cl := range childLines {
				if !strings.HasPrefix(strings.TrimSpace(cl), "#") && !strings.HasPrefix(strings.TrimSpace(cl), "//") {
					allCommented = false
					break
				}
			}

			if format == "yaml" {
				if allCommented {
					*lines = append(*lines, fmt.Sprintf("%s# %s:", indent, name))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s:", indent, name))
				}
				*lines = append(*lines, childLines...)
			} else {
				if allCommented {
					*lines = append(*lines, fmt.Sprintf("%s// %s: {", indent, name))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s// }", indent))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s: {", indent, name))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s}", indent))
				}
			}
			return nil
		}

		forcePrompt, attrDefault := initPromptAttr(fv)
		defVal, hasDef := fv.Default()
		if hasDef && defVal.IsConcrete() {
			answers[strings.TrimPrefix(label, "values.")] = formatScalarValue(defVal, "yaml")
		}
		if fieldCommentAll {
			rendered := ""
			if hasDef && defVal.IsConcrete() {
				rendered = formatScalarValue(defVal, format)
			}
			if format == "yaml" {
				*lines = append(*lines, fmt.Sprintf("%s# %s: %s", indent, name, rendered))
			} else {
				*lines = append(*lines, fmt.Sprintf("%s// %s: %s", indent, name, rendered))
			}
			return nil
		}
		if hasDef && defVal.IsConcrete() && !forcePrompt {
			rendered := formatScalarValue(defVal, format)
			if format == "yaml" {
				*lines = append(*lines, fmt.Sprintf("%s# %s: %s", indent, name, rendered))
			} else {
				*lines = append(*lines, fmt.Sprintf("%s// %s: %s", indent, name, rendered))
			}
			return nil
		}
		if fv.IsConcrete() {
			answers[strings.TrimPrefix(label, "values.")] = formatScalarValue(fv, "yaml")
			if !forcePrompt {
				return nil
			}
		}

		promptDefault := attrDefault
		kind := fv.IncompleteKind()
		if hasDef && defVal.IsConcrete() {
			if promptDefault == "" {
				promptDefault = formatScalarValue(defVal, "yaml")
			}
			kind = defVal.Kind()
		}

		for _, doc := range fv.Doc() {
			for _, line := range strings.Split(strings.TrimSpace(doc.Text()), "\n") {
				t := strings.TrimSpace(line)
				if t != "" {
					_, _ = fmt.Fprintf(eng.Out, "# %s\n", t)
				}
			}
		}
		input, promptErr := eng.PromptLine(label, promptDefault, stringOptions(fv)...)
		if promptErr != nil {
			return promptErr
		}
		// PromptLine returns the default for a blank line, so "" and '' are the
		// escape hatches for clearing a pre-filled string default.
		if kind == cue.StringKind && isExplicitEmpty(input) {
			input = ""
		}
		formatted := formatPromptedValue(input, kind, format)
		answers[strings.TrimPrefix(label, "values.")] = input
		*lines = append(*lines, fmt.Sprintf("%s%s: %s", indent, name, formatted))
		return nil
	}

	// Defer fields whose @init(on=...) dependency is not answered yet, so
	// gating does not depend on CUE's lexical field order.
	pending := fields
	for len(pending) > 0 {
		var deferred []field
		for _, f := range pending {
			dep, hasDep := initOnAttr(f.fv)
			_, answered := answers[strings.TrimPrefix(dep, "values.")]
			if hasDep && !answered {
				deferred = append(deferred, f)
				continue
			}
			err = emit(f)
			if err != nil {
				return err
			}
		}
		if len(deferred) == len(pending) {
			// No dependency was answered in this sweep (missing or non-scalar
			// "on" path); emit the rest without gating.
			for _, f := range deferred {
				err = emit(f)
				if err != nil {
					return err
				}
			}
			break
		}
		pending = deferred
	}

	return nil
}

// isExplicitEmpty reports whether a prompt answer asks for an explicitly empty
// string. A blank line keeps the default, so an explicit empty value is entered
// as a pair of double or single quotes.
func isExplicitEmpty(input string) bool {
	return input == `""` || input == "''"
}

// stringOptions lists the string branches of a disjunction like
// *"cpu" | "nvenc" | "vaapi", so prompts can show the allowed choices.
// Returns nil for non-strings and plain (non-disjunction) strings.
func stringOptions(v cue.Value) []string {
	if v.IncompleteKind() != cue.StringKind {
		return nil
	}
	var opts []string
	collectStringOptions(v.Syntax(cue.Raw()), &opts)
	// A disjunction like *"cpu" | "cpu" | "nvenc" lists the default branch
	// twice in the AST; dedupe while preserving order.
	seen := map[string]bool{}
	uniq := opts[:0]
	for _, o := range opts {
		if !seen[o] {
			seen[o] = true
			uniq = append(uniq, o)
		}
	}
	if len(uniq) < 2 {
		return nil
	}
	return uniq
}

func collectStringOptions(n ast.Node, opts *[]string) {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		if n.Op == token.OR {
			collectStringOptions(n.X, opts)
			collectStringOptions(n.Y, opts)
		}
	case *ast.UnaryExpr:
		if n.Op == token.MUL { // default marker inside a disjunction
			collectStringOptions(n.X, opts)
		}
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			s, err := strconv.Unquote(n.Value)
			if err == nil {
				*opts = append(*opts, s)
			}
		}
	}
}

func initPromptAttr(fv cue.Value) (bool, string) {
	attr := fv.Attribute("init")
	if attr.Err() != nil {
		return false, ""
	}

	forcePrompt := false
	def := ""
	for i := 0; i < attr.NumArgs(); i++ {
		key, val := attr.Arg(i)
		if key == "prompt" && val == "" {
			forcePrompt = true
		}
		if key == "default" {
			return true, val
		}
	}

	return forcePrompt, def
}

// initOnAttr returns the @init(on="values.x.y") path of a field, if any.
func initOnAttr(fv cue.Value) (string, bool) {
	attr := fv.Attribute("init")
	if attr.Err() != nil {
		return "", false
	}
	for i := 0; i < attr.NumArgs(); i++ {
		key, val := attr.Arg(i)
		if key == "on" {
			return val, true
		}
	}
	return "", false
}

func formatScalarValue(v cue.Value, format string) string {
	switch v.Kind() {
	case cue.StringKind:
		s, _ := v.String()
		if format == "cue" {
			return strconv.Quote(s)
		}
		return s
	case cue.IntKind:
		n, _ := v.Int64()
		return strconv.FormatInt(n, 10)
	case cue.BoolKind:
		b, _ := v.Bool()
		return strconv.FormatBool(b)
	default:
		return fmt.Sprint(v)
	}
}

func formatPromptedValue(input string, kind cue.Kind, format string) string {
	if kind == cue.IntKind || kind == cue.BoolKind {
		return input
	}
	if format == "cue" {
		return strconv.Quote(input)
	}
	if strings.ContainsAny(input, ":#{}[]&*!|>'\"%@`") || input == "" {
		return strconv.Quote(input)
	}

	return input
}

func writeInitComposeYAML(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string, features *featureBlock) error {
	var buf strings.Builder
	fmt.Fprintf(&buf, "# Generated by: octoctl octo init %s\n", rawRef)
	fmt.Fprintf(&buf, "name: %s\n\n", project)
	buf.WriteString("x-octocompose:\n")
	buf.WriteString("  charts:\n")
	fmt.Fprintf(&buf, "    - chart: %s\n", formatPromptedValue(chartRef, cue.StringKind, "yaml"))
	if len(extensions) > 0 {
		buf.WriteString("      extensions:\n")
		for _, ext := range extensions {
			fmt.Fprintf(&buf, "        - %s\n", formatPromptedValue(ext, cue.StringKind, "yaml"))
		}
	}
	// A values: key with only commented lines parses as null and fails #XTopLevel validation.
	if hasUncommentedLine(valueLines) {
		buf.WriteString("      values:\n")
		for _, line := range valueLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	writeFeatureBlockYAML(&buf, features)

	return destRoot.WriteFile("compose.yaml", []byte(buf.String()), 0o600)
}

// writeFeatureBlockYAML writes the x-octocompose.octoctl.features section:
// per feature, the activation block's own keys and the prompted values.
func writeFeatureBlockYAML(buf *strings.Builder, features *featureBlock) {
	if features == nil || len(features.features) == 0 {
		return
	}
	buf.WriteString("  octoctl:\n")
	buf.WriteString("    features:\n")
	for _, f := range features.features {
		fmt.Fprintf(buf, "      %s:\n", formatPromptedValue(f.name, cue.StringKind, "yaml"))
		fmt.Fprintf(buf, "        %s:\n", features.operator)
		fmt.Fprintf(buf, "          %s:\n", strconv.Quote(features.context))
		for _, line := range featureBlockKeysYAML(f) {
			buf.WriteString("            ")
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
		valueLines := slices.Clone(f.globalLines)
		for _, s := range f.services {
			valueLines = append(valueLines, s.lines...)
		}
		if !hasUncommentedLine(valueLines) {
			continue
		}
		buf.WriteString("            values:\n")
		for _, line := range f.globalLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
		writeFeatureServicesYAML(buf, f.services)
	}
}

// featureBlockKeysYAML renders the activation block's own keys as YAML
// lines, ready to be indented under the feature's context key.
func featureBlockKeysYAML(f featureValues) []string {
	if len(f.block) == 0 {
		return nil
	}
	data, err := yaml.Marshal(f.block)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func writeFeatureServicesYAML(buf *strings.Builder, services []serviceValues) {
	withValues := make([]serviceValues, 0, len(services))
	for _, s := range services {
		if hasUncommentedLine(s.lines) {
			withValues = append(withValues, s)
		}
	}
	if len(withValues) == 0 {
		return
	}
	buf.WriteString("            services:\n")
	for _, s := range withValues {
		fmt.Fprintf(buf, "              %s:\n", formatPromptedValue(s.name, cue.StringKind, "yaml"))
		for _, line := range s.lines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
}

func hasUncommentedLine(lines []string) bool {
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" && !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "//") {
			return true
		}
	}

	return false
}

func writeInitComposeCUE(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string, features *featureBlock) error {
	var buf strings.Builder
	fmt.Fprintf(&buf, "// Generated by: octoctl octo init %s\n", rawRef)
	buf.WriteString("package stack\n\n")
	fmt.Fprintf(&buf, "name: %q\n\n", project)
	buf.WriteString("\"x-octocompose\": {\n")
	buf.WriteString("\tcharts: [\n")
	buf.WriteString("\t\t{\n")
	fmt.Fprintf(&buf, "\t\t\tchart: %q\n", chartRef)
	if len(extensions) > 0 {
		buf.WriteString("\t\t\textensions: [\n")
		for _, ext := range extensions {
			fmt.Fprintf(&buf, "\t\t\t\t%q,\n", ext)
		}
		buf.WriteString("\t\t\t]\n")
	}
	if hasUncommentedLine(valueLines) {
		buf.WriteString("\t\t\tvalues: {\n")
		for _, line := range valueLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
		buf.WriteString("\t\t\t}\n")
	}
	buf.WriteString("\t\t},\n")
	buf.WriteString("\t]\n")
	writeFeatureBlockCUE(&buf, features)
	buf.WriteString("}\n")

	return destRoot.WriteFile("compose.cue", []byte(buf.String()), 0o600)
}

// writeFeatureBlockCUE writes the x-octocompose.octoctl.features section:
// per feature, the activation block's own keys and the prompted values.
func writeFeatureBlockCUE(buf *strings.Builder, features *featureBlock) {
	if features == nil || len(features.features) == 0 {
		return
	}
	buf.WriteString("\toctoctl: {\n")
	buf.WriteString("\t\tfeatures: {\n")
	for _, f := range features.features {
		fmt.Fprintf(buf, "\t\t\t%q: {\n", f.name)
		fmt.Fprintf(buf, "\t\t\t\t%q: {\n", features.operator)
		fmt.Fprintf(buf, "\t\t\t\t\t%q: {\n", features.context)
		if len(f.block) > 0 {
			// JSON is valid CUE; the block's own keys are config, not
			// prompted text, so they can ride inline.
			data, err := json.Marshal(f.block)
			if err == nil {
				buf.WriteString("\t\t\t\t\t\t")
				buf.Write(data)
				buf.WriteByte('\n')
			}
		}
		valueLines := slices.Clone(f.globalLines)
		for _, s := range f.services {
			valueLines = append(valueLines, s.lines...)
		}
		if !hasUncommentedLine(valueLines) {
			buf.WriteString("\t\t\t\t\t}\n")
			buf.WriteString("\t\t\t\t}\n")
			buf.WriteString("\t\t\t}\n")
			continue
		}
		buf.WriteString("\t\t\t\t\t\tvalues: {\n")
		for _, line := range f.globalLines {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
		withValues := make([]serviceValues, 0, len(f.services))
		for _, s := range f.services {
			if hasUncommentedLine(s.lines) {
				withValues = append(withValues, s)
			}
		}
		if len(withValues) > 0 {
			buf.WriteString("\t\t\t\t\t\t\tservices: {\n")
			for _, s := range withValues {
				fmt.Fprintf(buf, "\t\t\t\t\t\t\t\t%q: {\n", s.name)
				for _, line := range s.lines {
					buf.WriteString(line)
					buf.WriteByte('\n')
				}
				buf.WriteString("\t\t\t\t\t\t\t\t}\n")
			}
			buf.WriteString("\t\t\t\t\t\t\t}\n")
		}
		buf.WriteString("\t\t\t\t\t\t}\n")
		buf.WriteString("\t\t\t\t\t}\n")
		buf.WriteString("\t\t\t\t}\n")
		buf.WriteString("\t\t\t}\n")
	}
	buf.WriteString("\t\t}\n")
	buf.WriteString("\t}\n")
}

func selectInitExtensions(
	eng *octo.Engine,
	baseVal cue.Value,
	discovered []string,
	assumeYes bool,
) ([]string, error) {
	type extInfo struct {
		description string
		isDefault   bool
	}
	meta := make(map[string]extInfo, len(discovered))
	metaExts := baseVal.LookupPath(cue.MakePath(cue.Str("meta"), cue.Str("extensions")))
	if metaExts.Exists() {
		iter, err := metaExts.Fields(cue.Optional(true))
		if err == nil {
			for iter.Next() {
				name := iter.Selector().Unquoted()
				ev := iter.Value()
				var info extInfo
				d := ev.LookupPath(cue.MakePath(cue.Str("description")))
				if d.Exists() {
					info.description, _ = d.String()
				}
				def := ev.LookupPath(cue.MakePath(cue.Str("default")))
				if def.Exists() {
					info.isDefault, _ = def.Bool()
				}
				meta[name] = info
			}
		}
	}

	var defaults []string
	for _, name := range discovered {
		if meta[name].isDefault {
			defaults = append(defaults, name)
		}
	}

	if assumeYes {
		return defaults, nil
	}

	_, _ = fmt.Fprintf(eng.Out, "Available extensions:\n")
	for _, name := range discovered {
		info := meta[name]
		marker := ""
		if info.isDefault {
			marker = " (default)"
		}
		if info.description != "" {
			_, _ = fmt.Fprintf(eng.Out, "  - %s%s: %s\n", name, marker, info.description)
		} else {
			_, _ = fmt.Fprintf(eng.Out, "  - %s%s\n", name, marker)
		}
	}

	defaultPrompt := strings.Join(defaults, ",")
	ans, err := eng.PromptLine("Extensions to enable (comma-separated, or \"none\")", defaultPrompt)
	if err != nil {
		return nil, err
	}

	return parseExtensionSelection([]string{ans}, discovered)
}

func parseExtensionSelection(raw []string, discovered []string) ([]string, error) {
	avail := make(map[string]bool, len(discovered))
	for _, name := range discovered {
		avail[name] = true
	}

	var tokens []string
	for _, entry := range raw {
		for _, part := range strings.Split(entry, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			tokens = append(tokens, trimmed)
		}
	}
	if len(tokens) == 0 {
		return nil, nil
	}

	hasNone := false
	for _, tok := range tokens {
		if tok == "none" {
			hasNone = true
			break
		}
	}
	if hasNone {
		if len(tokens) > 1 {
			return nil, fmt.Errorf("cannot combine \"none\" with other extensions")
		}
		return nil, nil
	}

	seen := make(map[string]bool, len(tokens))
	var selected []string
	for _, tok := range tokens {
		if !avail[tok] {
			return nil, fmt.Errorf("%w %q (available: %s)", render.ErrUnknownExtension, tok, strings.Join(discovered, ", "))
		}
		if seen[tok] {
			continue
		}
		seen[tok] = true
		selected = append(selected, tok)
	}

	return selected, nil
}
