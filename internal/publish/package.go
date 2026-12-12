package publish

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"

	"cuelang.org/go/cue"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/octo"
	"github.com/octocompose/octoctl/internal/render"
)

// PackageOptions carries what the chart package command reads.
type PackageOptions struct {
	Dir  string
	JSON bool
}

// LibraryPackage is the read-only view of a library package: tag bindings with
// their resolved image, version dirs with their newest revision, default
// image, and variants, and the flavor channels.
type LibraryPackage struct {
	Tags     map[string]LibraryBinding `json:"tags"`
	Versions map[string]LibraryVersion `json:"versions"`
	Channels map[string][]string       `json:"channels"`
}

// LibraryBinding is a tag or variant binding with its resolved image.
type LibraryBinding struct {
	Image string `json:"image"`
}

// LibraryVersion is one version dir of a package.
type LibraryVersion struct {
	Revision int                       `json:"r"`
	Image    string                    `json:"image"`
	Variants map[string]LibraryBinding `json:"variants"`
}

// ChartPackage prints a library package's tag bindings, versions, and
// channels, as JSON for scripts (--json) or as a human-readable summary.
func ChartPackage(eng *octo.Engine, opts PackageOptions) error {
	pkg, err := ReadLibraryPackage(opts.Dir)
	if err != nil {
		return err
	}

	if opts.JSON {
		data, err := json.MarshalIndent(pkg, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(eng.Out, string(data))
		return err
	}

	_, err = fmt.Fprintf(eng.Out, "%s: %d tag(s), %d version(s)\n", opts.Dir, len(pkg.Tags), len(pkg.Versions))
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(pkg.Tags)) {
		_, err = fmt.Fprintf(eng.Out, "  tag       %-16s %s\n", name, pkg.Tags[name].Image)
		if err != nil {
			return err
		}
	}
	for _, ver := range slices.Sorted(maps.Keys(pkg.Versions)) {
		v := pkg.Versions[ver]
		_, err = fmt.Fprintf(eng.Out, "  version   %-16s r%d %s\n", ver, v.Revision, v.Image)
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(v.Variants)) {
			_, err = fmt.Fprintf(eng.Out, "  variant   %-16s %s\n", name, v.Variants[name].Image)
			if err != nil {
				return err
			}
		}
	}
	for _, flavor := range slices.Sorted(maps.Keys(pkg.Channels)) {
		_, err = fmt.Fprintf(eng.Out, "  channel   %-16s %v\n", flavor, pkg.Channels[flavor])
		if err != nil {
			return err
		}
	}
	return nil
}

// ReadLibraryPackage resolves a library package dir into its read-only view.
func ReadLibraryPackage(pkgDir string) (LibraryPackage, error) {
	pkg := LibraryPackage{
		Tags:     map[string]LibraryBinding{},
		Versions: map[string]LibraryVersion{},
		Channels: map[string][]string{},
	}

	manifest, err := render.LoadLibraryManifest(pkgDir)
	if err != nil {
		return LibraryPackage{}, fmt.Errorf("loading package.cue in %s: %w", pkgDir, err)
	}

	tags := manifest.LookupPath(cue.MakePath(cue.Str("tags")))
	if tags.Exists() {
		iter, err := tags.Fields()
		if err != nil {
			return LibraryPackage{}, fmt.Errorf("reading tags in %s: %w", pkgDir, err)
		}
		for iter.Next() {
			image, err := bindingImage(iter.Value(), "tag "+iter.Selector().Unquoted())
			if err != nil {
				return LibraryPackage{}, fmt.Errorf("reading tags in %s: %w", pkgDir, err)
			}
			pkg.Tags[iter.Selector().Unquoted()] = LibraryBinding{Image: image}
		}
	}

	channels := manifest.LookupPath(cue.MakePath(cue.Str("channels")))
	if channels.Exists() {
		err = channels.Decode(&pkg.Channels)
		if err != nil {
			return LibraryPackage{}, fmt.Errorf("reading channels in %s: %w", pkgDir, err)
		}
	}

	versions, err := git.DiscoverVersions(pkgDir)
	if err != nil {
		return LibraryPackage{}, err
	}
	for _, v := range versions {
		cur, ok := pkg.Versions[v.Semver]
		if ok && v.Revision <= cur.Revision {
			continue
		}
		verDir := filepath.Join(pkgDir, v.Semver, fmt.Sprintf("r%d", v.Revision))
		val, err := render.LoadLibraryVersionDir(verDir)
		if err != nil {
			return LibraryPackage{}, fmt.Errorf("loading %s: %w", verDir, err)
		}

		out := LibraryVersion{Revision: v.Revision, Variants: map[string]LibraryBinding{}}
		out.Image, err = bindingImage(val.LookupPath(cue.MakePath(cue.Def("Service"))), "#Service")
		if err != nil {
			return LibraryPackage{}, fmt.Errorf("loading %s: %w", verDir, err)
		}

		variants := val.LookupPath(cue.MakePath(cue.Str("variants")))
		if variants.Exists() {
			iter, iterErr := variants.Fields()
			if iterErr != nil {
				return LibraryPackage{}, fmt.Errorf("reading variants in %s: %w", verDir, iterErr)
			}
			for iter.Next() {
				image, imgErr := bindingImage(iter.Value(), "variant "+iter.Selector().Unquoted())
				if imgErr != nil {
					return LibraryPackage{}, fmt.Errorf("reading variants in %s: %w", verDir, imgErr)
				}
				out.Variants[iter.Selector().Unquoted()] = LibraryBinding{Image: image}
			}
		}
		pkg.Versions[v.Semver] = out
	}

	return pkg, nil
}

// bindingImage resolves the concrete default image of a #Service value.
func bindingImage(v cue.Value, what string) (string, error) {
	img := v.LookupPath(cue.MakePath(cue.Str("image")))
	if !img.Exists() {
		return "", fmt.Errorf("%s has no image", what)
	}
	def, _ := img.Default()
	s, err := def.String()
	if err != nil {
		return "", fmt.Errorf("%s has no concrete image: %w", what, err)
	}
	return s, nil
}
