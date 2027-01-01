package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"cuelang.org/go/cue"
	"cuelang.org/go/cue/cuecontext"
	"cuelang.org/go/cue/parser"
	"go.yaml.in/yaml/v3"
)

// ErrNotFound reports that no Compose deployment file exists in the target directory.
var ErrNotFound = errors.New("no compose file found")

// Format identifies the syntax of the user deployment file.
type Format string

const (
	// FormatYAML represents a YAML Compose file (compose.yaml, docker-compose.yaml, etc.).
	FormatYAML Format = "yaml"
	// FormatCUE represents a CUE Compose file (compose.cue).
	FormatCUE Format = "cue"
)

// Input holds the discovered base Compose file and optional operator overlay.
type Input struct {
	Format      Format
	BaseFile    string
	OverlayFile string
}

// RewriteConfig maps source registry or repository prefixes to replacement prefixes.
type RewriteConfig struct {
	Rewrite map[string]string `yaml:"rewrite"`
}

// AgeConfig holds host-local identity paths and recipient overrides for age encryption.
type AgeConfig struct {
	Recipients []string `yaml:"recipients"`
	Identities []string `yaml:"identities"`
}

// FeatureConfig is the features tree: feature name -> operator -> context ->
// arbitrary feature values (open map, validated by each feature's CUE definition).
type FeatureConfig = map[string]any

// Octoctl holds runtime CLI settings from global config and x-octocompose.octoctl.
type Octoctl struct {
	Operator   string        `yaml:"operator" json:"operator"`
	Backup     string        `yaml:"backup" json:"backup"`
	Registries RewriteConfig `yaml:"registries" json:"registries"`
	Repos      RewriteConfig `yaml:"repos" json:"repos"`
	Age        AgeConfig     `yaml:"age" json:"age"`
	Features   FeatureConfig `yaml:"features" json:"features"`
}

var yamlCandidates = []string{
	"compose.yaml",
	"compose.yml",
	"docker-compose.yaml",
	"docker-compose.yml",
}

// Discover finds the Compose deployment file and optional operator overlay in dir.
func Discover(dir string, operator string) (Input, error) {
	for _, name := range yamlCandidates {
		base := filepath.Join(dir, name)
		info, err := os.Stat(base)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return Input{}, fmt.Errorf("stat %s: %w", base, err)
		}
		if info.IsDir() {
			continue
		}

		in := Input{
			Format:   FormatYAML,
			BaseFile: base,
		}
		if operator != "" {
			ext := filepath.Ext(name)
			stem := strings.TrimSuffix(name, ext)
			overlay := filepath.Join(dir, stem+"."+operator+ext)
			overlayInfo, overlayErr := os.Stat(overlay)
			if overlayErr == nil && !overlayInfo.IsDir() {
				in.OverlayFile = overlay
			}
		}

		return in, nil
	}

	cueFile := filepath.Join(dir, "compose.cue")
	info, err := os.Stat(cueFile)
	if err == nil && !info.IsDir() {
		return Input{
			Format:   FormatCUE,
			BaseFile: cueFile,
		}, nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Input{}, fmt.Errorf("stat %s: %w", cueFile, err)
	}

	return Input{}, fmt.Errorf("%w in %s", ErrNotFound, dir)
}

// GlobalConfigPath returns the default user-level octoctl config file path.
func GlobalConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolving user config dir: %w", err)
	}

	return filepath.Join(dir, "octocompose", "config.yaml"), nil
}

// globalFile is the layout of the global config file.
type globalFile struct {
	Octoctl Octoctl `yaml:"octoctl"`
}

// LoadGlobal reads optional user-level octoctl defaults from path; unknown keys are an error.
func LoadGlobal(path string) (Octoctl, error) {
	if path == "" {
		return Octoctl{}, nil
	}

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Octoctl{}, nil
		}
		return Octoctl{}, fmt.Errorf("reading global config %s: %w", path, err)
	}

	var doc globalFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	err = dec.Decode(&doc)
	if err != nil && !errors.Is(err, io.EOF) {
		return Octoctl{}, fmt.Errorf("parsing global config %s: %w", path, err)
	}

	return doc.Octoctl, nil
}

// MergeOctoctl overlays deployment octoctl settings on top of global defaults.
func MergeOctoctl(base Octoctl, override Octoctl) Octoctl {
	out := Octoctl{
		Operator: base.Operator,
		Backup:   base.Backup,
		Age: AgeConfig{
			Recipients: slices.Clone(base.Age.Recipients),
			Identities: slices.Clone(base.Age.Identities),
		},
	}

	if override.Operator != "" {
		out.Operator = override.Operator
	}
	if override.Backup != "" {
		out.Backup = override.Backup
	}

	if len(base.Registries.Rewrite) > 0 || len(override.Registries.Rewrite) > 0 {
		out.Registries.Rewrite = make(map[string]string, len(base.Registries.Rewrite)+len(override.Registries.Rewrite))
		maps.Copy(out.Registries.Rewrite, base.Registries.Rewrite)
		maps.Copy(out.Registries.Rewrite, override.Registries.Rewrite)
	}

	if len(base.Repos.Rewrite) > 0 || len(override.Repos.Rewrite) > 0 {
		out.Repos.Rewrite = make(map[string]string, len(base.Repos.Rewrite)+len(override.Repos.Rewrite))
		maps.Copy(out.Repos.Rewrite, base.Repos.Rewrite)
		maps.Copy(out.Repos.Rewrite, override.Repos.Rewrite)
	}

	if len(override.Age.Recipients) > 0 {
		out.Age.Recipients = slices.Clone(override.Age.Recipients)
	}
	if len(override.Age.Identities) > 0 {
		out.Age.Identities = slices.Clone(override.Age.Identities)
	}

	out.Features = mergeFeatures(base.Features, override.Features)

	return out
}

// mergeFeatures deep-merges feature configs: deployment overrides global per
// feature -> operator -> context.
func mergeFeatures(base, override FeatureConfig) FeatureConfig {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	return deepMergeMaps(base, override)
}

func deepMergeMaps(base, override map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		existing, ok := out[k]
		if ok {
			em, ok := existing.(map[string]any)
			if ok {
				vm, ok := v.(map[string]any)
				if ok {
					out[k] = deepMergeMaps(em, vm)
					continue
				}
			}
		}
		out[k] = v
	}
	return out
}

// LoadDeploymentOctoctl reads x-octocompose.octoctl from the compose file in dir; missing compose files return an empty Octoctl.
func LoadDeploymentOctoctl(dir string, operator string) (Octoctl, error) {
	in, err := Discover(dir, operator)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return Octoctl{}, nil
		}
		return Octoctl{}, err
	}

	if in.Format == FormatCUE {
		return loadDeploymentOctoctlCUE(in.BaseFile)
	}

	data, err := LoadYAML(in.BaseFile, in.OverlayFile)
	if err != nil {
		return Octoctl{}, err
	}

	var doc struct {
		Octo struct {
			Octoctl Octoctl `yaml:"octoctl"`
		} `yaml:"x-octocompose"`
	}
	err = yaml.Unmarshal(data, &doc)
	if err != nil {
		return Octoctl{}, fmt.Errorf("parsing %s: %w", in.BaseFile, err)
	}

	return doc.Octo.Octoctl, nil
}

func loadDeploymentOctoctlCUE(path string) (Octoctl, error) {
	file, err := parser.ParseFile(path, nil)
	if err != nil {
		return Octoctl{}, fmt.Errorf("parsing %s: %w", path, err)
	}

	val := cuecontext.New().BuildFile(file)
	octVal := val.LookupPath(cue.MakePath(cue.Str("x-octocompose"), cue.Str("octoctl")))
	if !octVal.Exists() {
		return Octoctl{}, nil
	}

	// compose.cue may leave fields non-concrete when @if(...) build tags are inactive; skip those gracefully.
	validateErr := octVal.Validate(cue.Concrete(true))
	if validateErr != nil {
		return Octoctl{}, nil //nolint:nilerr // non-concrete CUE fields outside active build tags are optional here
	}

	raw, err := octVal.MarshalJSON()
	if err != nil {
		return Octoctl{}, fmt.Errorf("encoding x-octocompose.octoctl from %s: %w", path, err)
	}

	var out Octoctl
	err = json.Unmarshal(raw, &out)
	if err != nil {
		return Octoctl{}, fmt.Errorf("decoding x-octocompose.octoctl from %s: %w", path, err)
	}

	return out, nil
}

// Peek reads best-effort project name and configured operator from compose.yaml or compose.cue in dir.
func Peek(dir string) (string, string) {
	in, err := Discover(dir, "")
	if err != nil {
		return "", ""
	}

	if in.Format == FormatCUE {
		return peekCUE(in.BaseFile)
	}

	data, err := os.ReadFile(in.BaseFile)
	if err != nil {
		return "", ""
	}

	var doc struct {
		Name string `yaml:"name"`
		Octo struct {
			Octoctl struct {
				Operator string `yaml:"operator"`
			} `yaml:"octoctl"`
		} `yaml:"x-octocompose"`
	}
	err = yaml.Unmarshal(data, &doc)
	if err != nil {
		return "", ""
	}

	return doc.Name, doc.Octo.Octoctl.Operator
}

func peekCUE(path string) (string, string) {
	file, err := parser.ParseFile(path, nil)
	if err != nil {
		return "", ""
	}

	val := cuecontext.New().BuildFile(file)
	name, _ := val.LookupPath(cue.MakePath(cue.Str("name"))).String()
	op, _ := val.LookupPath(cue.MakePath(cue.Str("x-octocompose"), cue.Str("octoctl"), cue.Str("operator"))).String()

	return name, op
}
