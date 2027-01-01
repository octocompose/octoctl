package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
)

// Exec runs a foreground subprocess attached to e.In/e.Out/e.Err with extraEnv merged onto os.Environ().
func (e *Engine) Exec(ctx context.Context, dir string, extraEnv []string, name string, args ...string) error {
	return e.ExecWithStderr(ctx, dir, extraEnv, e.Err, name, args...)
}

// ExecWithStderr runs a foreground subprocess with stderr routed to a custom writer.
func (e *Engine) ExecWithStderr(ctx context.Context, dir string, extraEnv []string, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // executes operator engine CLI
	cmd.Dir = dir
	cmd.Stdin = e.In
	cmd.Stdout = e.Out
	cmd.Stderr = stderr
	// envSecrets were filtered against os.Environ by SetEnvSecrets, so they
	// only fill variables the user has not set themselves.
	extra := extraEnv
	if len(e.envSecrets) > 0 {
		extra = append(slices.Clone(e.envSecrets), extraEnv...)
	}
	cmd.Env = mergeEnv(os.Environ(), extra)

	err := cmd.Start()
	if err != nil {
		return err
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	done := make(chan struct{})
	go func() {
		for {
			select {
			case sig := <-sigCh:
				// The terminal sends Ctrl-C to the child itself.
				if sig == os.Interrupt && inForeground() {
					continue
				}
				_ = cmd.Process.Signal(sig)
			case <-done:
				return
			}
		}
	}()

	waitErr := cmd.Wait()
	signal.Stop(sigCh)
	close(done)

	return waitErr
}

// ExecOutput runs a subprocess quietly and returns stdout, for Available and Exists probes.
func ExecOutput(ctx context.Context, dir string, extraEnv []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // executes operator engine CLI probe
	cmd.Dir = dir
	cmd.Env = mergeEnv(os.Environ(), extraEnv)

	return cmd.Output()
}

// ProjectExistsInJSON reports whether project appears in Compose ls --format json output (array or NDJSON).
func ProjectExistsInJSON(data []byte, project string) (bool, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return false, nil
	}

	type lsEntry struct {
		Name string `json:"Name"`
	}

	if trimmed[0] == '[' {
		var entries []lsEntry
		err := json.Unmarshal(trimmed, &entries)
		if err != nil {
			return false, fmt.Errorf("parsing compose ls JSON array: %w", err)
		}
		for _, entry := range entries {
			if entry.Name == project {
				return true, nil
			}
		}
		return false, nil
	}

	dec := json.NewDecoder(bytes.NewReader(trimmed))
	for {
		var entry lsEntry
		err := dec.Decode(&entry)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return false, fmt.Errorf("parsing compose ls JSON stream: %w", err)
		}
		if entry.Name == project {
			return true, nil
		}
	}

	return false, nil
}

// HasEnvSecrets reports whether composeFile declares top-level secrets with an environment: source.
func HasEnvSecrets(composeFile string) (bool, error) {
	data, err := os.ReadFile(composeFile)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", composeFile, err)
	}

	secrets, err := parseSecretsMap(data)
	if err != nil {
		return false, fmt.Errorf("parsing %s: %w", composeFile, err)
	}
	if secrets == nil {
		return false, nil
	}
	for i := 0; i+1 < len(secrets.Content); i += 2 {
		kind, _ := classifySecret(secrets.Content[i+1])
		if kind == SecretEnvManaged || kind == SecretEnvUnmanaged {
			return true, nil
		}
	}

	return false, nil
}

// HasLocalFiles reports whether composeFile references local secret, config, or bind-mount files.
func HasLocalFiles(composeFile string) (bool, error) {
	buildDir := filepath.Dir(composeFile)
	for _, sub := range []string{"secrets", "files"} {
		entries, err := os.ReadDir(filepath.Join(buildDir, sub))
		if err == nil && len(entries) > 0 {
			return true, nil
		}
	}

	data, err := os.ReadFile(composeFile)
	if err != nil {
		return false, fmt.Errorf("reading %s: %w", composeFile, err)
	}

	var doc yaml.Node
	err = yaml.Unmarshal(data, &doc)
	if err != nil {
		return false, fmt.Errorf("parsing %s: %w", composeFile, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return false, nil
	}

	root := doc.Content[0]
	for _, section := range []string{"secrets", "configs"} {
		m := yamlMapVal(root, section)
		if m == nil || m.Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i+1 < len(m.Content); i += 2 {
			f := yamlMapVal(m.Content[i+1], "file")
			if f != nil && f.Kind == yaml.ScalarNode && strings.TrimSpace(f.Value) != "" {
				return true, nil
			}
		}
	}

	services := yamlMapVal(root, "services")
	if services != nil && services.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(services.Content); i += 2 {
			vols := yamlMapVal(services.Content[i+1], "volumes")
			if vols == nil || vols.Kind != yaml.SequenceNode {
				continue
			}
			for _, item := range vols.Content {
				switch item.Kind {
				case yaml.ScalarNode:
					src, _, ok := strings.Cut(item.Value, ":")
					if ok && (strings.HasPrefix(src, "/") || strings.HasPrefix(src, ".")) {
						return true, nil
					}
				case yaml.MappingNode:
					typ := yamlMapVal(item, "type")
					if typ != nil && typ.Kind == yaml.ScalarNode && typ.Value == "bind" {
						return true, nil
					}
				default:
				}
			}
		}
	}

	return false, nil
}

func mergeEnv(base []string, extra []string) []string {
	if len(extra) == 0 {
		return base
	}

	overrides := make(map[string]string, len(extra))
	for _, kv := range extra {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			overrides[k] = kv
		}
	}

	out := make([]string, 0, len(base)+len(extra))
	for _, kv := range base {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			_, replaced := overrides[k]
			if replaced {
				continue
			}
		}
		out = append(out, kv)
	}
	out = append(out, extra...)

	return out
}

func yamlMapVal(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}

	return nil
}
