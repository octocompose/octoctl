package render

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/load"
	"cuelang.org/go/cue/parser"

	"github.com/octocompose/octoctl/internal/git"
	"github.com/octocompose/octoctl/internal/shared"
)

// The two CUE package names of a library package: package.cue declares pkg,
// every file in a <semver>/r<N> version dir declares ver. The split is
// load-bearing - the same name on both sides of the package boundary is an
// import cycle, and a version file drifted to pkg only fails to load once a
// tag happens to import it, so the clause is checked by reading it.
const (
	// LibraryManifestPackage is the package.cue package name.
	LibraryManifestPackage = "pkg"

	// LibraryVersionPackage is the version dir package name.
	LibraryVersionPackage = "ver"
)

// libraryAllowlist names the non-CUE files an entry under a library package
// may be besides package.cue and version dirs.
var libraryAllowlist = []string{"README.md", "config.json"}

// ValidateLibraryPackages validates every library package under moduleRoot's
// packages/library: each package.cue declares package pkg and loads with every
// tag binding resolving, each <semver>/r<N> version dir declares package ver
// and validates as a chart dir, and every entry under a package is a version
// dir, package.cue, or an allowlisted non-CUE file. It returns the number of
// validated version dirs.
func ValidateLibraryPackages(moduleRoot string) (int, error) {
	libRoot := filepath.Join(moduleRoot, filepath.FromSlash(shared.LibraryDir))
	rootEntries, err := os.ReadDir(libRoot)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	count := 0
	// A directory holding a package.cue is a package at any depth; other
	// directories are traversed, their content is not octoctl's to judge.
	var walk func(dir string) error
	walk = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !e.IsDir() && e.Name() == "package.cue" {
				n, err := validateLibraryPackageDir(moduleRoot, dir)
				if err != nil {
					return err
				}
				count += n
				return nil
			}
		}
		for _, e := range entries {
			if e.IsDir() {
				err = walk(filepath.Join(dir, e.Name()))
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	for _, e := range rootEntries {
		if !e.IsDir() {
			continue
		}
		err = walk(filepath.Join(libRoot, e.Name()))
		if err != nil {
			return 0, err
		}
	}

	return count, nil
}

// validateLibraryPackageDir validates one package dir and returns its number
// of version dirs.
func validateLibraryPackageDir(moduleRoot string, pkgDir string) (int, error) {
	rel := func(dir string) string {
		out, err := filepath.Rel(moduleRoot, dir)
		if err != nil {
			return dir
		}
		return filepath.ToSlash(out)
	}

	err := ValidateLibraryManifest(pkgDir)
	if err != nil {
		return 0, fmt.Errorf("package %s: %w", rel(pkgDir), err)
	}

	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		return 0, err
	}
	versions, err := git.DiscoverVersions(pkgDir)
	if err != nil {
		return 0, err
	}

	count := 0
	for _, e := range entries {
		name := e.Name()
		full := filepath.Join(pkgDir, name)
		switch {
		case !e.IsDir() && name == "package.cue":
			continue
		case !e.IsDir() && allowlistedLibraryFile(name):
			continue
		case e.IsDir() && git.ValidateVersionSegment(name) == nil:
			found := 0
			for _, v := range versions {
				if v.Semver != name {
					continue
				}
				verDir := filepath.Join(full, fmt.Sprintf("r%d", v.Revision))
				err = ValidateLibraryVersionDir(verDir)
				if err != nil {
					return 0, fmt.Errorf("package version %s: %w", rel(verDir), err)
				}
				found++
			}
			if found == 0 {
				return 0, fmt.Errorf("package %s: %s is a version dir with no r<N> revision dirs", rel(pkgDir), name)
			}
			count += found
		default:
			return 0, fmt.Errorf("package %s: %s is not a version dir, package.cue, or a listed non-CUE file (%s)",
				rel(pkgDir), name, strings.Join(libraryAllowlist, ", "))
		}
	}

	return count, nil
}

func allowlistedLibraryFile(name string) bool {
	for _, allowed := range libraryAllowlist {
		if name == allowed {
			return true
		}
	}
	return false
}

// LibraryAllowlist names the non-CUE files an entry under a library package
// may hold besides package.cue and version dirs.
func LibraryAllowlist() []string {
	return slices.Clone(libraryAllowlist)
}

// ValidateLibraryManifest loads a library package's package.cue instance so
// every tag binding resolves.
func ValidateLibraryManifest(pkgDir string) error {
	manifest := filepath.Join(pkgDir, "package.cue")
	err := checkCuePackage(manifest, LibraryManifestPackage)
	if err != nil {
		return err
	}

	val, err := loadDirInstance(pkgDir)
	if err != nil {
		return err
	}
	return val.Validate()
}

// LoadLibraryManifest loads a library package's package.cue instance without
// validating it.
func LoadLibraryManifest(pkgDir string) (cue.Value, error) {
	err := checkCuePackage(filepath.Join(pkgDir, "package.cue"), LibraryManifestPackage)
	if err != nil {
		return cue.Value{}, err
	}
	return loadDirInstance(pkgDir)
}

// LoadLibraryVersionDir loads a library version dir's CUE instance without
// validating it.
func LoadLibraryVersionDir(verDir string) (cue.Value, error) {
	files, err := dirCUEFiles(verDir)
	if err != nil {
		return cue.Value{}, err
	}
	if len(files) == 0 {
		return cue.Value{}, fmt.Errorf("no .cue files in %s", verDir)
	}
	for _, f := range files {
		err = checkCuePackage(f, LibraryVersionPackage)
		if err != nil {
			return cue.Value{}, err
		}
	}
	return loadDirInstance(verDir)
}

// ValidateLibraryVersionDir validates a library <semver>/r<N> dir: every .cue
// file in it declares package ver, and the dir validates as a chart dir.
func ValidateLibraryVersionDir(verDir string) error {
	_, err := LoadLibraryVersionDir(verDir)
	if err != nil {
		return err
	}
	return ValidateChartDir(verDir)
}

// checkCuePackage reports whether file's package clause declares want.
func checkCuePackage(file string, want string) error {
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("reading %s: %w", file, err)
	}
	f, err := parser.ParseFile(file, data)
	if err != nil {
		return fmt.Errorf("parsing %s: %w", file, err)
	}
	if got := f.PackageName(); got != want {
		return fmt.Errorf("%s declares package %q, expected %q", file, got, want)
	}
	return nil
}

// loadDirInstance loads the CUE package in dir as one instance.
func loadDirInstance(dir string) (cue.Value, error) {
	insts := load.Instances([]string{"."}, &load.Config{Dir: dir})
	if len(insts) == 0 {
		return cue.Value{}, fmt.Errorf("loading CUE in %s: no instances found", dir)
	}
	if insts[0].Err != nil {
		return cue.Value{}, fmt.Errorf("loading CUE in %s: %w", dir, insts[0].Err)
	}
	val := cuecontext.New().BuildInstance(insts[0])
	err := val.Err()
	if err != nil {
		return cue.Value{}, fmt.Errorf("building CUE in %s: %w", dir, err)
	}
	return val, nil
}
