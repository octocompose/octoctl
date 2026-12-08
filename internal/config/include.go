package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ErrIncludeCycle reports a circular Compose include chain.
var ErrIncludeCycle = errors.New("circular compose include")

// ErrInvalidInclude reports a malformed, escaping, or unsupported Compose include entry.
var ErrInvalidInclude = errors.New("invalid compose include")

// LoadYAML loads a YAML Compose file and optional operator overlay, recursively resolving and stripping include:.
func LoadYAML(baseFile string, overlayFile string) ([]byte, error) {
	dir := filepath.Dir(baseFile)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("opening deployment dir %s: %w", dir, err)
	}
	defer func() {
		_ = root.Close()
	}()

	data, err := loadYAMLFile(root, filepath.Base(baseFile), nil)
	if err != nil {
		return nil, err
	}

	if overlayFile != "" {
		overlayRel, err := filepath.Rel(dir, overlayFile)
		if err != nil {
			return nil, fmt.Errorf("resolving overlay file %s: %w", overlayFile, err)
		}
		overlayData, err := loadYAMLFile(root, filepath.ToSlash(overlayRel), nil)
		if err != nil {
			return nil, err
		}
		data, err = MergeYAML(data, overlayData)
		if err != nil {
			return nil, fmt.Errorf("merging %s over %s: %w", overlayFile, baseFile, err)
		}
	}

	return data, nil
}

func loadYAMLFile(root *os.Root, relPath string, stack []string) ([]byte, error) {
	cleaned := path.Clean(relPath)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return nil, fmt.Errorf("%w: path %q escapes deployment directory", ErrInvalidInclude, relPath)
	}
	if slices.Contains(stack, cleaned) {
		chain := append(slices.Clone(stack), cleaned)
		return nil, fmt.Errorf("%w: %s", ErrIncludeCycle, strings.Join(chain, " -> "))
	}

	raw, err := root.ReadFile(filepath.FromSlash(cleaned))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", cleaned, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}

	var doc yaml.Node
	err = yaml.Unmarshal(raw, &doc)
	if err != nil {
		return nil, fmt.Errorf("parsing %s: %w", cleaned, err)
	}
	if len(doc.Content) == 0 {
		return raw, nil
	}

	rootMap := doc.Content[0]
	if rootMap.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("parsing %s: YAML root must be a mapping", cleaned)
	}

	includeIdx := -1
	for i := 0; i+1 < len(rootMap.Content); i += 2 {
		if rootMap.Content[i].Value == "include" {
			includeIdx = i
			break
		}
	}
	if includeIdx == -1 {
		return raw, nil
	}

	includePaths, err := parseIncludeNode(rootMap.Content[includeIdx+1], cleaned)
	if err != nil {
		return nil, err
	}

	rootMap.Content = append(rootMap.Content[:includeIdx], rootMap.Content[includeIdx+2:]...)

	var selfBuf bytes.Buffer
	enc := yaml.NewEncoder(&selfBuf)
	enc.SetIndent(2)
	err = enc.Encode(&doc)
	if err != nil {
		return nil, fmt.Errorf("encoding %s: %w", cleaned, err)
	}
	err = enc.Close()
	if err != nil {
		return nil, fmt.Errorf("closing encoder for %s: %w", cleaned, err)
	}

	nextStack := append(slices.Clone(stack), cleaned)
	parentDir := path.Dir(cleaned)

	var merged []byte
	for _, inc := range includePaths {
		if filepath.IsAbs(inc) || strings.HasPrefix(inc, "/") || strings.Contains(inc, `\`) {
			return nil, fmt.Errorf("%w: %q in %s must be a relative path", ErrInvalidInclude, inc, cleaned)
		}
		target := path.Join(parentDir, inc)
		incData, err := loadYAMLFile(root, target, nextStack)
		if err != nil {
			return nil, err
		}
		merged, err = MergeYAML(merged, incData)
		if err != nil {
			return nil, fmt.Errorf("merging include %s into %s: %w", target, cleaned, err)
		}
	}

	merged, err = MergeYAML(merged, selfBuf.Bytes())
	if err != nil {
		return nil, fmt.Errorf("merging %s over includes: %w", cleaned, err)
	}

	return merged, nil
}

func parseIncludeNode(node *yaml.Node, file string) ([]string, error) {
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%w: include in %s must be a list", ErrInvalidInclude, file)
	}

	var paths []string
	for _, item := range node.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			if item.Tag != "!!str" || strings.TrimSpace(item.Value) == "" {
				return nil, fmt.Errorf("%w: include entry in %s must be a non-empty string", ErrInvalidInclude, file)
			}
			paths = append(paths, item.Value)
		case yaml.MappingNode:
			var pathNode *yaml.Node
			for i := 0; i+1 < len(item.Content); i += 2 {
				key := item.Content[i].Value
				if key != "path" {
					return nil, fmt.Errorf("%w: unsupported include field %q in %s", ErrInvalidInclude, key, file)
				}
				pathNode = item.Content[i+1]
			}
			if pathNode == nil {
				return nil, fmt.Errorf("%w: include object in %s requires path", ErrInvalidInclude, file)
			}
			switch pathNode.Kind {
			case yaml.ScalarNode:
				if pathNode.Tag != "!!str" || strings.TrimSpace(pathNode.Value) == "" {
					return nil, fmt.Errorf("%w: include path in %s must be a non-empty string", ErrInvalidInclude, file)
				}
				paths = append(paths, pathNode.Value)
			case yaml.SequenceNode:
				if len(pathNode.Content) == 0 {
					return nil, fmt.Errorf("%w: include path list in %s must not be empty", ErrInvalidInclude, file)
				}
				for _, entry := range pathNode.Content {
					if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" || strings.TrimSpace(entry.Value) == "" {
						return nil, fmt.Errorf("%w: include path entry in %s must be a non-empty string", ErrInvalidInclude, file)
					}
					paths = append(paths, entry.Value)
				}
			default:
				return nil, fmt.Errorf("%w: include path in %s must be a string or list of strings", ErrInvalidInclude, file)
			}
		default:
			return nil, fmt.Errorf("%w: unsupported include entry in %s", ErrInvalidInclude, file)
		}
	}

	return paths, nil
}
