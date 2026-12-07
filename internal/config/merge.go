package config

import (
	"bytes"
	"fmt"

	"go.yaml.in/yaml/v3"
)

// MergeYAML merges overlay YAML over base YAML with recursive map merging and scalar/list replacement.
func MergeYAML(base []byte, overlay []byte) ([]byte, error) {
	if len(bytes.TrimSpace(overlay)) == 0 {
		return bytes.Clone(base), nil
	}
	if len(bytes.TrimSpace(base)) == 0 {
		return bytes.Clone(overlay), nil
	}

	var baseDoc yaml.Node
	err := yaml.Unmarshal(base, &baseDoc)
	if err != nil {
		return nil, fmt.Errorf("parsing base YAML: %w", err)
	}

	var overlayDoc yaml.Node
	err = yaml.Unmarshal(overlay, &overlayDoc)
	if err != nil {
		return nil, fmt.Errorf("parsing overlay YAML: %w", err)
	}

	if len(baseDoc.Content) == 0 {
		return bytes.Clone(overlay), nil
	}
	if len(overlayDoc.Content) == 0 {
		return bytes.Clone(base), nil
	}

	baseRoot := baseDoc.Content[0]
	overlayRoot := overlayDoc.Content[0]
	if baseRoot.Kind != yaml.MappingNode || overlayRoot.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("YAML root must be a mapping")
	}

	mergeMapping(baseRoot, overlayRoot)

	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	err = enc.Encode(&baseDoc)
	if err != nil {
		return nil, fmt.Errorf("encoding merged YAML: %w", err)
	}
	err = enc.Close()
	if err != nil {
		return nil, fmt.Errorf("closing YAML encoder: %w", err)
	}

	return buf.Bytes(), nil
}

func mergeMapping(dst *yaml.Node, src *yaml.Node) {
	for i := 0; i+1 < len(src.Content); i += 2 {
		key := src.Content[i]
		val := src.Content[i+1]

		idx := -1
		for j := 0; j+1 < len(dst.Content); j += 2 {
			if dst.Content[j].Value == key.Value {
				idx = j
				break
			}
		}

		if idx == -1 {
			dst.Content = append(dst.Content, key, val)
			continue
		}

		existing := dst.Content[idx+1]
		if existing.Kind == yaml.MappingNode && val.Kind == yaml.MappingNode {
			mergeMapping(existing, val)
			continue
		}

		dst.Content[idx+1] = val
	}
}
