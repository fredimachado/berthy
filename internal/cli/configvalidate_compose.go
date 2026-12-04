package cli

import (
	"maps"
	"regexp"
	"slices"
	"strings"

	"berthy/internal/deploy"
	"berthy/internal/manifest"

	"go.yaml.in/yaml/v3"
)

const composeNetworkWarning = "compose file joins no network named ${BERTHY_NETWORK}: its services cannot reach the environment's other apps by name"

func composeYAMLDiagnostics(roots []*yaml.Node, location manifest.Problem) (problems, warnings manifest.Problems) {
	// Compose merges documents in order. A later document can reset build or ports from an earlier one.
	if len(roots) == 1 {
		problems = composeServiceProblems(roots[0], location)
	}
	for _, root := range roots {
		fields, _ := composeFields(root)
		networks, _ := composeFields(fields["networks"].value)
		for _, network := range networks {
			fields, _ := composeFields(network.value)
			if name := composeAliasValue(fields["name"].value); name != nil && name.ShortTag() == "!!str" &&
				(name.Value == "${BERTHY_NETWORK}" || name.Value == "$BERTHY_NETWORK") {
				return problems, nil
			}
		}
	}
	location.Message = composeNetworkWarning
	if len(roots) > 0 {
		location.Line, location.Column = roots[0].Line, roots[0].Column
	}
	return problems, manifest.Problems{location}
}

func composeServiceProblems(root *yaml.Node, location manifest.Problem) manifest.Problems {
	fields, known := composeFields(root)
	if !known {
		return nil
	}
	services, known := composeFields(fields["services"].value)
	if !known {
		return nil
	}
	var problems manifest.Problems
	for _, name := range slices.Sorted(maps.Keys(services)) {
		fields, known := composeFields(services[name].value)
		// A profiled service may be absent from the agent's resolved configuration.
		profiles := composeAliasValue(fields["profiles"].value)
		if !known || profiles != nil && profiles.ShortTag() != "!!null" && profiles.Tag != "!reset" &&
			(profiles.Kind != yaml.SequenceNode || len(profiles.Content) > 0) {
			continue
		}
		build := fields["build"]
		if value := composeAliasValue(build.value); value != nil && value.ShortTag() != "!!null" && value.Tag != "!reset" {
			location.Line, location.Column = build.key.Line, build.key.Column
			location.Message = deploy.BuildBlocker(name)
			problems = append(problems, location)
		}
		ports := composeAliasValue(fields["ports"].value)
		if ports == nil || ports.Kind != yaml.SequenceNode || ports.Tag == "!reset" {
			continue
		}
		for _, entry := range ports.Content {
			if published := publicComposePort(entry); published != "" {
				location.Line, location.Column = entry.Line, entry.Column
				location.Message = deploy.PortBlocker(name, published)
				problems = append(problems, location)
				break
			}
		}
	}
	return problems
}

type composeField struct {
	key, value *yaml.Node
}

// composeFields returns the fields declared directly and whether they describe the whole mapping.
func composeFields(node *yaml.Node) (map[string]composeField, bool) {
	node = composeAliasValue(node)
	if node == nil || node.Kind != yaml.MappingNode || node.Tag == "!reset" {
		return nil, false
	}
	fields := make(map[string]composeField)
	known := true
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.ShortTag() != "!!str" || fields[key.Value].key != nil {
			known = false
			continue
		}
		fields[key.Value] = composeField{key, node.Content[i+1]}
	}
	return fields, known
}

func composeAliasValue(node *yaml.Node) *yaml.Node {
	if node != nil && node.Kind == yaml.AliasNode {
		return node.Alias
	}
	return node
}

var composePublishedPort = regexp.MustCompile(`^[0-9]{1,5}(-[0-9]{1,5})?$`)

func publicComposePort(entry *yaml.Node) string {
	if unresolvedComposePort(entry) {
		return ""
	}
	var host, published string
	switch entry.Kind {
	case yaml.ScalarNode:
		spec, _, _ := strings.Cut(entry.Value, "/")
		end := strings.LastIndexByte(spec, ':')
		if end < 0 {
			return ""
		}
		published = spec[:end]
		if start := strings.LastIndexByte(published, ':'); start >= 0 {
			host, published = published[:start], published[start+1:]
			if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
				host = host[1 : len(host)-1]
			}
		}
	case yaml.MappingNode:
		fields, known := composeFields(entry)
		port := fields["published"].value
		if !known || port == nil || port.Kind != yaml.ScalarNode || (port.ShortTag() != "!!str" && port.ShortTag() != "!!int") {
			return ""
		}
		published = port.Value
		if ip := fields["host_ip"].value; ip != nil && ip.ShortTag() != "!!null" {
			if ip.ShortTag() != "!!str" {
				return ""
			}
			host = ip.Value
		}
	}
	if (host == "" || host == "0.0.0.0" || host == "::") && composePublishedPort.MatchString(published) {
		return published
	}
	return ""
}

func unresolvedComposePort(node *yaml.Node) bool {
	if node.Kind == yaml.AliasNode || node.Tag == "!reset" || strings.Contains(node.Value, "$") {
		return true
	}
	for _, child := range node.Content {
		if unresolvedComposePort(child) {
			return true
		}
	}
	return false
}
