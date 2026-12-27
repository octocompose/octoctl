package render

import (
	"fmt"
	"io"
	"slices"

	"cuelang.org/go/cue"
)

// CollectMessages reads the chart's diagnostics model (errors, warnings,
// deprecations, info, refuses) plus service deprecated markers from inst.
func CollectMessages(inst cue.Value) (errs, warnings, deprecations, info []string, refuses map[string]string) {
	diag := inst.LookupPath(cue.MakePath(cue.Str("diagnostics")))
	if diag.Exists() {
		errs = appendUnique(errs, stringList(diag.LookupPath(cue.MakePath(cue.Str("errors")))))
		warnings = appendUnique(warnings, stringList(diag.LookupPath(cue.MakePath(cue.Str("warnings")))))
		deprecations = appendUnique(deprecations, stringList(diag.LookupPath(cue.MakePath(cue.Str("deprecations")))))
		info = appendUnique(info, stringList(diag.LookupPath(cue.MakePath(cue.Str("info")))))
		refuses = stringMap(diag.LookupPath(cue.MakePath(cue.Str("refuses"))))
	}

	services := inst.LookupPath(cue.MakePath(cue.Str("services")))
	if services.Exists() {
		iter, err := services.Fields()
		if err == nil {
			var names []string
			for iter.Next() {
				names = append(names, iter.Selector().Unquoted())
			}
			slices.Sort(names)

			for _, name := range names {
				dep := services.LookupPath(cue.MakePath(cue.Str(name), cue.Str("x-octocompose"), cue.Str("deprecated")))
				if !dep.Exists() {
					continue
				}
				s, strErr := dep.String()
				if strErr == nil {
					deprecations = appendUnique(deprecations, []string{s})
				}
			}
		}
	}

	return errs, warnings, deprecations, info, refuses
}

// PrintMessages writes errs, warnings, deprecations, and info to w in
// deterministic severity order.
func PrintMessages(w io.Writer, errs, warnings, deprecations, info []string) error {
	for _, msg := range errs {
		_, err := fmt.Fprintf(w, "error: %s\n", msg)
		if err != nil {
			return err
		}
	}
	for _, msg := range warnings {
		_, err := fmt.Fprintf(w, "warning: %s\n", msg)
		if err != nil {
			return err
		}
	}
	for _, msg := range deprecations {
		_, err := fmt.Fprintf(w, "deprecated: %s\n", msg)
		if err != nil {
			return err
		}
	}
	for _, msg := range info {
		_, err := fmt.Fprintf(w, "info: %s\n", msg)
		if err != nil {
			return err
		}
	}

	return nil
}

func stringList(v cue.Value) []string {
	if !v.Exists() {
		return nil
	}
	iter, err := v.List()
	if err != nil {
		return nil
	}
	var out []string
	for iter.Next() {
		s, strErr := iter.Value().String()
		if strErr == nil {
			out = append(out, s)
		}
	}

	return out
}

func stringMap(v cue.Value) map[string]string {
	if !v.Exists() {
		return nil
	}
	iter, err := v.Fields()
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	for iter.Next() {
		s, strErr := iter.Value().String()
		if strErr == nil {
			out[iter.Selector().Unquoted()] = s
		}
	}

	return out
}

func appendUnique(dst, src []string) []string {
	for _, s := range src {
		if s != "" && !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}

	return dst
}
