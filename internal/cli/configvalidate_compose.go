package cli

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"berthy/internal/deploy"
	"berthy/internal/manifest"

	"go.yaml.in/yaml/v3"
)

const composeNetworkWarning = "compose file joins no network named ${BERTHY_NETWORK}: its services cannot reach the environment's other apps by name"

type composeYAML struct {
	Services map[string]map[string]any `yaml:"services"`
	Networks map[string]struct {
		Name string `yaml:"name"`
	} `yaml:"networks"`
}

func composeYAMLDiagnostics(roots []*yaml.Node, location manifest.Problem) (problems, warnings manifest.Problems) {
	for _, root := range roots {
		normalizeComposeResets(root)
		var file composeYAML
		if err := root.Decode(&file); err != nil {
			return nil, nil
		}
		// A later document can reset build or ports from an earlier one.
		if len(roots) == 1 {
			problems = composeServiceProblems(root, file.Services, location)
		}
		for _, network := range file.Networks {
			if network.Name == "${BERTHY_NETWORK}" || network.Name == "$BERTHY_NETWORK" {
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

func composeServiceProblems(root *yaml.Node, services map[string]map[string]any, location manifest.Problem) manifest.Problems {
	servicesKey, serviceNodes := composeYAMLField(root, "services")
	var problems manifest.Problems
	for _, name := range slices.Sorted(maps.Keys(services)) {
		service := services[name]
		_, extends := service["extends"]
		profiles, profileList := service["profiles"].([]any)
		// An extending service can inherit a profile and disappear from the agent's configuration.
		if extends || service["profiles"] != nil && (!profileList || len(profiles) > 0) {
			continue
		}
		serviceKey, serviceNode := composeYAMLField(serviceNodes, name)
		serviceAt := firstComposeNode(serviceKey, servicesKey, root)
		if service["build"] != nil {
			buildKey, _ := composeYAMLField(serviceNode, "build")
			problems = append(problems, composeProblemAt(location, firstComposeNode(buildKey, serviceAt), deploy.BuildBlocker(name)))
		}
		ports, _ := service["ports"].([]any)
		portsKey, portsNode := composeYAMLField(serviceNode, "ports")
		for i, entry := range ports {
			if published := publicComposePort(entry); published != "" {
				at := firstComposeNode(portsKey, serviceAt)
				if portsNode != nil && portsNode.Kind == yaml.SequenceNode && i < len(portsNode.Content) {
					at = portsNode.Content[i]
				}
				problems = append(problems, composeProblemAt(location, at, deploy.PortBlocker(name, published)))
				break
			}
		}
	}
	return problems
}

func composeProblemAt(problem manifest.Problem, at *yaml.Node, message string) manifest.Problem {
	problem.Line, problem.Column = at.Line, at.Column
	problem.Message = message
	return problem
}

// composeYAMLField finds the source of a directly written field.
func composeYAMLField(node *yaml.Node, name string) (key, value *yaml.Node) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Kind == yaml.ScalarNode && node.Content[i].Value == name {
			return node.Content[i], node.Content[i+1]
		}
	}
	return nil, nil
}

func firstComposeNode(nodes ...*yaml.Node) *yaml.Node {
	for _, node := range nodes {
		if node != nil {
			return node
		}
	}
	return nil
}

// yaml.v3 resolves YAML merges but does not implement Compose's reset tag.
func normalizeComposeResets(node *yaml.Node) {
	if node.Tag == "!reset" {
		node.Kind, node.Tag, node.Value, node.Content = yaml.ScalarNode, "!!null", "", nil
		return
	}
	for _, child := range node.Content {
		normalizeComposeResets(child)
	}
}

var composePublishedPort = regexp.MustCompile(`^[0-9]{1,5}(-[0-9]{1,5})?$`)

func publicComposePort(entry any) string {
	if unresolvedComposePort(entry) {
		return ""
	}
	var host, published string
	switch entry := entry.(type) {
	case string:
		spec, _, _ := strings.Cut(entry, "/")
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
	case map[string]any:
		switch port := entry["published"].(type) {
		case int:
			published = strconv.Itoa(port)
		case string:
			published = port
		}
		if ip := entry["host_ip"]; ip != nil {
			var ok bool
			if host, ok = ip.(string); !ok {
				return ""
			}
		}
	}
	if (host == "" || host == "0.0.0.0" || host == "::") && composePublishedPort.MatchString(published) {
		return published
	}
	return ""
}

func unresolvedComposePort(value any) bool {
	switch value := value.(type) {
	case string:
		return strings.Contains(value, "$")
	case map[string]any:
		for key, child := range value {
			if strings.Contains(key, "$") || unresolvedComposePort(child) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if unresolvedComposePort(child) {
				return true
			}
		}
	case map[any]any:
		return true
	}
	return false
}
