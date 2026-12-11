package octo

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// SecretSourceKind classifies how a top-level Compose secret entry is sourced.
type SecretSourceKind int

const (
	// SecretNotDeclared means the name has no top-level secrets entry.
	SecretNotDeclared SecretSourceKind = iota
	// SecretFileSource is a file: secret; the returned value is the declared path.
	SecretFileSource
	// SecretEnvManaged is an environment: secret carrying x-octocompose metadata.
	SecretEnvManaged
	// SecretEnvUnmanaged is an environment: secret without x-octocompose metadata.
	SecretEnvUnmanaged
	// SecretExternalSource is an external: secret provided by the operator.
	SecretExternalSource
	// SecretNoSource is a declared secret with neither file: nor environment:.
	SecretNoSource
)

// SecretSource classifies the top-level secrets.<name> entry in composeYAML,
// returning the kind and the declared file path or environment variable name.
func SecretSource(composeYAML []byte, name string) (SecretSourceKind, string, error) {
	secrets, err := parseSecretsMap(composeYAML)
	if err != nil {
		return SecretNotDeclared, "", err
	}
	if secrets == nil {
		return SecretNotDeclared, "", nil
	}
	sec := yamlMapVal(secrets, name)
	if sec == nil {
		return SecretNotDeclared, "", nil
	}
	kind, val := classifySecret(sec)
	return kind, val, nil
}

// SecretNames lists the top-level secret names declared in composeYAML.
func SecretNames(composeYAML []byte) ([]string, error) {
	secrets, err := parseSecretsMap(composeYAML)
	if err != nil {
		return nil, err
	}
	if secrets == nil {
		return nil, nil
	}
	names := make([]string, 0, len(secrets.Content)/2)
	for i := 0; i+1 < len(secrets.Content); i += 2 {
		names = append(names, secrets.Content[i].Value)
	}
	return names, nil
}

// parseSecretsMap parses composeYAML and returns its top-level secrets mapping.
func parseSecretsMap(composeYAML []byte) (*yaml.Node, error) {
	var doc yaml.Node
	err := yaml.Unmarshal(composeYAML, &doc)
	if err != nil {
		return nil, fmt.Errorf("parsing compose YAML: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, nil
	}
	secrets := yamlMapVal(doc.Content[0], "secrets")
	if secrets == nil || secrets.Kind != yaml.MappingNode {
		return nil, nil
	}
	return secrets, nil
}

func classifySecret(sec *yaml.Node) (SecretSourceKind, string) {
	if sec.Kind != yaml.MappingNode {
		return SecretNoSource, ""
	}
	if ext := yamlMapVal(sec, "external"); ext != nil && (ext.Kind != yaml.ScalarNode || ext.Value != "false") {
		return SecretExternalSource, ""
	}

	fileNode := yamlMapVal(sec, "file")
	envNode := yamlMapVal(sec, "environment")
	hasFile := fileNode != nil && fileNode.Kind == yaml.ScalarNode && strings.TrimSpace(fileNode.Value) != ""
	hasEnv := envNode != nil && envNode.Kind == yaml.ScalarNode && strings.TrimSpace(envNode.Value) != ""

	switch {
	case hasFile:
		return SecretFileSource, fileNode.Value
	case hasEnv && yamlMapVal(sec, "x-octocompose") != nil:
		return SecretEnvManaged, envNode.Value
	case hasEnv:
		return SecretEnvUnmanaged, envNode.Value
	default:
		return SecretNoSource, ""
	}
}
