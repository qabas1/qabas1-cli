package compose

import (
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// ServicesForImage returns services using one Compose image interpolation key.
// It reads the release's Compose document, so newly added workers sharing an
// image join scoped deploys without a CLI release.
func ServicesForImage(raw []byte, imageKey string) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse compose services: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("compose root must be a mapping")
	}
	services := mappingValue(doc.Content[0], "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("compose services must be a mapping")
	}
	var out []string
	needle := "${" + imageKey
	for i := 0; i+1 < len(services.Content); i += 2 {
		image := mappingValue(services.Content[i+1], "image")
		if image != nil && (image.Value == needle+"}" ||
			len(image.Value) > len(needle) && image.Value[:len(needle)+1] == needle+":") {
			out = append(out, services.Content[i].Value)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no compose services use %s", imageKey)
	}
	return out, nil
}

// WorkerEntrypointsForImage reads long-running Node worker commands from the
// release Compose document. The one-shot migration service and HTTP API are
// intentionally excluded; new API-image workers need no CLI-side name list.
func WorkerEntrypointsForImage(raw []byte, imageKey string) ([]string, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse compose services: %w", err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("compose root must be a mapping")
	}
	services := mappingValue(doc.Content[0], "services")
	if services == nil || services.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("compose services must be a mapping")
	}
	needle := "${" + imageKey
	seen := map[string]bool{}
	var paths []string
	for i := 0; i+1 < len(services.Content); i += 2 {
		name, service := services.Content[i].Value, services.Content[i+1]
		image := mappingValue(service, "image")
		if image == nil || !(image.Value == needle+"}" ||
			len(image.Value) > len(needle) && image.Value[:len(needle)+1] == needle+":") {
			continue
		}
		if name == "api" || scalarValue(mappingValue(service, "restart")) == "no" {
			continue
		}
		command := mappingValue(service, "command")
		args := commandArgs(command)
		if len(args) < 2 || args[0] != "node" || !strings.HasPrefix(args[1], "dist/") ||
			!strings.HasSuffix(args[1], ".js") || strings.Contains(args[1], "..") {
			return nil, fmt.Errorf("API-image worker %s needs an explicit node dist/*.js command", name)
		}
		if !seen[args[1]] {
			seen[args[1]] = true
			paths = append(paths, args[1])
		}
	}
	return paths, nil
}

func scalarValue(node *yaml.Node) string {
	if node == nil || node.Kind != yaml.ScalarNode {
		return ""
	}
	return node.Value
}

func commandArgs(node *yaml.Node) []string {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.ScalarNode {
		return strings.Fields(node.Value)
	}
	if node.Kind != yaml.SequenceNode {
		return nil
	}
	args := make([]string, 0, len(node.Content))
	for _, child := range node.Content {
		if child.Kind != yaml.ScalarNode {
			return nil
		}
		args = append(args, child.Value)
	}
	return args
}

func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}
