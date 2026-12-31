package initx

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/ast"
	"cuelang.org/go/cue/literal"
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
// collectValuePrompts walks a values definition and prompts every field
// carrying an @init attribute, writing the answers as compose values lines.
// A pattern-constrained struct field (e.g. lib/network's static addresses,
// keyed by rendered service name) is prompted per rendered service when
// propose is non-nil: the walker lists the chart's services, asks for a
// selection, and prompts the instantiated pattern per chosen service. Such
// per-service groups prompt after every other field at their level, because
// the rendered names depend on the values prompted around them (the prefix).
// propose is nil for callers that handle per-service values themselves.
func collectValuePrompts(eng *octo.Engine, val cue.Value, path []string, baseLevels int, format string, lines *[]string, commentAll bool, answers map[string]string, propose func() ([]string, error)) error {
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
	// Per-service groups render service names from the values prompted
	// around them (the prefix), and gated groups (@init(on=...)) need
	// their dependency answered first, so both prompt after every plain
	// field at their level.
	var plain, gated, perService []field
	for _, f := range fields {
		switch {
		case propose != nil && containsPatternPrompt(f.fv):
			perService = append(perService, f)
		case containsGatedPrompt(f.fv, answers):
			gated = append(gated, f)
		default:
			plain = append(plain, f)
		}
	}
	fields = append(append(plain, gated...), perService...)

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
			probe, isPattern := patternProbe(fv)
			if isPattern && propose != nil && hasInitPrompt(probe) {
				childLines, err = promptPatternServices(eng, fv, childPath, baseLevels, format, fieldCommentAll, answers, propose)
				if err != nil {
					return err
				}
			} else {
				err = collectValuePrompts(eng, fv, childPath, baseLevels, format, &childLines, fieldCommentAll, answers, propose)
				if err != nil {
					return err
				}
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
					*lines = append(*lines, fmt.Sprintf("%s# %s:", indent, formatKey(name, format)))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s:", indent, formatKey(name, format)))
				}
				*lines = append(*lines, childLines...)
			} else {
				if allCommented {
					*lines = append(*lines, fmt.Sprintf("%s// %s: {", indent, formatKey(name, format)))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s// }", indent))
				} else {
					*lines = append(*lines, fmt.Sprintf("%s%s: {", indent, formatKey(name, format)))
					*lines = append(*lines, childLines...)
					*lines = append(*lines, fmt.Sprintf("%s}", indent))
				}
			}
			return nil
		}

		forcePrompt, attrDefault := initPromptAttr(fv)
		publish := initPublishAttr(fv)
		if publish {
			forcePrompt = true
		}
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
		depMsg, deprecated := deprecatedAttr(fv)
		if deprecated {
			if depMsg != "" {
				_, _ = fmt.Fprintf(eng.Out, "deprecated: %s, still accepted\n", depMsg)
			} else {
				_, _ = fmt.Fprintf(eng.Out, "deprecated: still accepted\n")
			}
		}
		// Enforce a =~... shape constraint at prompt time; a blank keeps the
		// default, which the schema already vouches for.
		pats := matchPatterns(fv)
		opts := stringOptions(fv)

		// A published-port binding (lib/ports) asks where to publish the
		// container port - the binding's key - with the explicit-empty
		// answer ("" or '') leaving the port unpublished.
		promptLabel := label
		if publish {
			container := name
			if len(path) > 0 {
				container = path[len(path)-1]
			}
			promptLabel = fmt.Sprintf("Which port do you want to publish %s to (\"\" means none)", container)
		} else if kind == cue.StringKind && promptDefault != "" && len(opts) == 0 {
			allowsEmpty := true
			for _, re := range pats {
				if !re.MatchString("") {
					allowsEmpty = false
					break
				}
			}
			if allowsEmpty {
				promptLabel = fmt.Sprintf("%s (\"\" for empty)", label)
			}
		}
		var input string
		for {
			var promptErr error
			input, promptErr = eng.PromptLine(promptLabel, promptDefault, opts...)
			if promptErr != nil {
				return promptErr
			}
			// PromptLine returns the default for a blank line, so "" and '' are the
			// escape hatches for clearing a pre-filled string default; the
			// explicit empty is the user's answer, not a mismatch.
			if kind == cue.StringKind && isExplicitEmpty(input) {
				input = ""
				break
			}
			if input == promptDefault {
				break
			}
			mismatch := ""
			for _, re := range pats {
				if !re.MatchString(input) {
					mismatch = re.String()
					break
				}
			}
			if mismatch == "" {
				break
			}
			_, _ = fmt.Fprintf(eng.Out, "  %q does not match %s; try again, or press enter to keep %q\n", input, mismatch, promptDefault)
		}
		formatted := formatPromptedValue(input, kind, format)
		answers[strings.TrimPrefix(label, "values.")] = input
		*lines = append(*lines, fmt.Sprintf("%s%s: %s", indent, formatKey(name, format), formatted))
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

// initPublishAttr reports whether a field carries @init(publish): a
// published-port binding (lib/ports) prompted as publish yes/no, then host.
func initPublishAttr(fv cue.Value) bool {
	attr := fv.Attribute("init")
	if attr.Err() != nil {
		return false
	}
	for i := 0; i < attr.NumArgs(); i++ {
		key, val := attr.Arg(i)
		if key == "publish" && val == "" {
			return true
		}
	}

	return false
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

// deprecatedAttr returns the text of a field's @deprecated(...) attribute, if present.
func deprecatedAttr(fv cue.Value) (string, bool) {
	attr := fv.Attribute("deprecated")
	if attr.Err() != nil {
		return "", false
	}
	if attr.NumArgs() == 1 {
		s, err := attr.String(0)
		if err == nil {
			return s, true
		}
	}

	return strings.TrimSpace(attr.Contents()), true
}

// matchPatterns returns the =~... regexes a value's schema declares, so
// prompts can enforce the declared shape before it reaches the compose file.
func matchPatterns(fv cue.Value) []*regexp.Regexp {
	var pats []*regexp.Regexp
	collectMatchPatterns(fv.Syntax(cue.Raw()), &pats)

	return pats
}

func collectMatchPatterns(n ast.Node, pats *[]*regexp.Regexp) {
	switch n := n.(type) {
	case *ast.BinaryExpr:
		collectMatchPatterns(n.X, pats)
		collectMatchPatterns(n.Y, pats)
	case *ast.UnaryExpr:
		// =~"..." parses as a unary MAT over the pattern literal.
		if n.Op == token.MAT {
			lit, ok := n.X.(*ast.BasicLit)
			if ok && lit.Kind == token.STRING {
				p, err := literal.Unquote(lit.Value)
				if err == nil {
					re, err := regexp.Compile(p)
					if err == nil {
						*pats = append(*pats, re)
					}
				}
			}
		}
		collectMatchPatterns(n.X, pats)
	}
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

// formatKey quotes a field name the compose format would read back as
// something else: YAML parses "8081" as an int and CUE cannot parse it as
// an identifier at all, and a Go-map fill of either then poisons the chart
// instance's interpolated keys.
func formatKey(name string, format string) string {
	if name == "" {
		return name
	}
	if format == "cue" {
		if !isCueIdent(name) {
			return strconv.Quote(name)
		}
		return name
	}
	if readsAsNonStringYAML(name) {
		return strconv.Quote(name)
	}

	return name
}

func isCueIdent(s string) bool {
	for i, r := range s {
		ident := r == '_' ||
			('a' <= r && r <= 'z') || ('A' <= r && r <= 'Z') ||
			(i > 0 && '0' <= r && r <= '9')
		if !ident {
			return false
		}
	}

	return true
}

// formatPromptedValue quotes an answer when the compose format needs it to
// stay the kind the schema declares.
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
	// A string answer that YAML would parse as a number, bool, or null
	// (e.g. "24" for a subnet) must stay quoted, or it changes type on
	// the way back in and fails the chart's schema.
	if kind == cue.StringKind && readsAsNonStringYAML(input) {
		return strconv.Quote(input)
	}

	return input
}

// readsAsNonStringYAML reports whether unquoting a scalar in a compose.yaml
// would change its type from string to something else.
func readsAsNonStringYAML(s string) bool {
	var v any
	err := yaml.Unmarshal([]byte(s), &v)
	if err != nil {
		return false
	}
	if v == nil {
		return true
	}
	_, isString := v.(string)

	return !isString
}

func writeInitComposeYAML(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string, backupMode string, features *featureBlock) error {
	var buf strings.Builder
	fmt.Fprintf(&buf, "# Generated by: octoctl octo init %s\n", rawRef)
	fmt.Fprintf(&buf, "name: %s\n\n", formatPromptedValue(project, cue.StringKind, "yaml"))
	buf.WriteString("x-octocompose:\n")
	buf.WriteString("  charts:\n")
	buf.WriteString(chartEntryYAML(chartRef, extensions, valueLines))
	writeOctoctlBlockYAML(&buf, backupMode, features)

	return destRoot.WriteFile("compose.yaml", []byte(buf.String()), 0o600)
}

// chartEntryYAML is one x-octocompose.charts entry with its dash at column 4.
func chartEntryYAML(chartRef string, extensions []string, valueLines []string) string {
	var buf strings.Builder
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

	return buf.String()
}

// writeOctoctlBlockYAML writes the x-octocompose.octoctl section (backup mode
// and/or per-feature activation blocks and prompted values).
func writeOctoctlBlockYAML(buf *strings.Builder, backupMode string, features *featureBlock) {
	hasFeatures := features != nil && len(features.features) > 0
	if backupMode == "" && !hasFeatures {
		return
	}
	buf.WriteString("  octoctl:\n")
	if backupMode != "" {
		fmt.Fprintf(buf, "    backup: %s\n", backupMode)
	}
	if !hasFeatures {
		return
	}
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
	buf.WriteString("              services:\n")
	for _, s := range withValues {
		fmt.Fprintf(buf, "                %s:\n", formatPromptedValue(s.name, cue.StringKind, "yaml"))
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

// patternProbe surfaces the per-entry schema of a pattern-constrained struct
// field: a field set with no declared entries but a pattern constraint whose
// template is a struct, meaning the entries are keyed by arbitrary names (the
// chart's rendered services) rather than declared fields.
func patternProbe(fv cue.Value) (cue.Value, bool) {
	if fv.IncompleteKind() != cue.StructKind {
		return cue.Value{}, false
	}
	iter, err := fv.Fields(cue.Optional(true))
	if err != nil {
		return cue.Value{}, false
	}
	if iter.Next() {
		return cue.Value{}, false // has declared entries
	}
	patterns, err := fv.Fields(cue.Patterns(true))
	if err != nil {
		return cue.Value{}, false
	}
	for patterns.Next() {
		tpl := patterns.Value()
		if tpl.IncompleteKind() == cue.StructKind {
			return tpl, true
		}
	}

	return cue.Value{}, false
}

// containsGatedPrompt reports whether a values subtree holds a field gated
// by @init(on=...) on a dependency that is not answered yet: the group's
// prompts need that answer, so it comes after the plain fields.
func containsGatedPrompt(v cue.Value, answers map[string]string) bool {
	if v.IncompleteKind() != cue.StructKind {
		return false
	}
	iter, err := v.Fields(cue.Optional(true))
	if err != nil {
		return false
	}
	for iter.Next() {
		fv := iter.Value()
		dep, ok := initOnAttr(fv)
		if ok {
			_, answered := answers[strings.TrimPrefix(dep, "values.")]
			if !answered {
				return true
			}
		}
		if containsGatedPrompt(fv, answers) {
			return true
		}
	}

	return false
}

// containsPatternPrompt reports whether a values subtree holds a
// pattern-constrained struct with prompted entries: a per-service group
// whose keys are rendered service names, which depend on the values prompted
// around them (the prefix).
func containsPatternPrompt(v cue.Value) bool {
	if v.IncompleteKind() != cue.StructKind {
		return false
	}
	probe, ok := patternProbe(v)
	if ok && hasInitPrompt(probe) {
		return true
	}
	iter, err := v.Fields(cue.Optional(true))
	if err != nil {
		return false
	}
	for iter.Next() {
		if containsPatternPrompt(iter.Value()) {
			return true
		}
	}

	return false
}

// hasInitPrompt reports whether any field of a probed pattern entry carries
// an @init(prompt) attribute worth asking for.
func hasInitPrompt(v cue.Value) bool {
	iter, err := v.Fields(cue.Optional(true))
	if err != nil {
		return false
	}
	for iter.Next() {
		forcePrompt, _ := initPromptAttr(iter.Value())
		if forcePrompt {
			return true
		}
	}

	return false
}

// promptPatternServices prompts one pattern-constrained values field per
// rendered service: it lists the chart's services, asks for a selection, and
// prompts the instantiated pattern per chosen service, returning the values
// lines to nest under the field. Nothing is written when the user selects
// none.
func promptPatternServices(eng *octo.Engine, fv cue.Value, childPath []string, baseLevels int, format string, commentAll bool, answers map[string]string, propose func() ([]string, error)) ([]string, error) {
	for _, doc := range fv.Doc() {
		for _, line := range strings.Split(strings.TrimSpace(doc.Text()), "\n") {
			t := strings.TrimSpace(line)
			if t != "" {
				_, _ = fmt.Fprintf(eng.Out, "# %s\n", t)
			}
		}
	}

	services, err := propose()
	if err != nil {
		return nil, err
	}
	if len(services) == 0 {
		return nil, nil
	}

	_, err = fmt.Fprintf(eng.Out, "Per-service values apply to:\n")
	if err != nil {
		return nil, err
	}
	for _, s := range services {
		_, err = fmt.Fprintf(eng.Out, "  - %s\n", s)
		if err != nil {
			return nil, err
		}
	}
	ans, err := eng.PromptLine("Services to configure (comma-separated, or \"none\")", "")
	if err != nil {
		return nil, err
	}
	chosen, err := parseServiceSelection(ans, services)
	if err != nil {
		return nil, err
	}
	if len(chosen) == 0 {
		return nil, nil
	}

	indentUnit := "  "
	if format == "cue" {
		indentUnit = "\t"
	}
	var out []string
	for _, svc := range chosen {
		svcPath := append(append([]string(nil), childPath...), svc)
		svcVal := fv.FillPath(cue.ParsePath(strconv.Quote(svc)), map[string]any{}).
			LookupPath(cue.ParsePath(strconv.Quote(svc)))
		var svcLines []string
		err = collectValuePrompts(eng, svcVal, svcPath, baseLevels, format, &svcLines, commentAll, answers, nil)
		if err != nil {
			return nil, err
		}
		if len(svcLines) == 0 {
			continue
		}

		allCommented := true
		for _, l := range svcLines {
			t := strings.TrimSpace(l)
			if !strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "//") {
				allCommented = false
				break
			}
		}

		indent := strings.Repeat(indentUnit, baseLevels+len(childPath)+2)
		if format == "yaml" {
			if allCommented {
				out = append(out, fmt.Sprintf("%s# %s:", indent, svc))
			} else {
				out = append(out, fmt.Sprintf("%s%s:", indent, svc))
			}
			out = append(out, svcLines...)
		} else {
			if allCommented {
				out = append(out, fmt.Sprintf("%s// %s: {", indent, svc))
				out = append(out, svcLines...)
				out = append(out, fmt.Sprintf("%s// }", indent))
			} else {
				out = append(out, fmt.Sprintf("%s%q: {", indent, svc))
				out = append(out, svcLines...)
				out = append(out, fmt.Sprintf("%s}", indent))
			}
		}
	}

	return out, nil
}

func writeInitComposeCUE(destRoot *os.Root, rawRef string, project string, chartRef string, extensions []string, valueLines []string, backupMode string, features *featureBlock) error {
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
	writeOctoctlBlockCUE(&buf, backupMode, features)
	buf.WriteString("}\n")

	return destRoot.WriteFile("compose.cue", []byte(buf.String()), 0o600)
}

// writeOctoctlBlockCUE writes the x-octocompose.octoctl section (backup mode
// and/or per-feature activation blocks and prompted values).
func writeOctoctlBlockCUE(buf *strings.Builder, backupMode string, features *featureBlock) {
	hasFeatures := features != nil && len(features.features) > 0
	if backupMode == "" && !hasFeatures {
		return
	}
	buf.WriteString("\toctoctl: {\n")
	if backupMode != "" {
		fmt.Fprintf(buf, "\t\tbackup: %q\n", backupMode)
	}
	if !hasFeatures {
		buf.WriteString("\t}\n")
		return
	}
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
