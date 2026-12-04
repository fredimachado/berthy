package cli

import (
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"berthy/internal/deploy"
	"berthy/internal/manifest"

	"go.yaml.in/yaml/v3"
)

const composeNetworkWarning = "compose file joins no network named ${BERTHY_NETWORK}: its services cannot reach the environment's other apps by name"

func composeYAMLDiagnostics(roots []*yaml.Node, network string, location manifest.Problem) (problems, warnings manifest.Problems) {
	// A later document can reset build or ports from an earlier one.
	if len(roots) == 1 {
		problems = composeServiceProblems(roots[0], location)
	}
	for _, root := range roots {
		if composeNetworkMayBeDeclared(root, network) {
			return problems, nil
		}
	}
	location.Message = composeNetworkWarning
	if len(roots) > 0 {
		location.Line, location.Column = roots[0].Line, roots[0].Column
	}
	return problems, manifest.Problems{location}
}

func composeNetworkMayBeDeclared(root *yaml.Node, network string) bool {
	if !literalComposeMapping(root) {
		return true
	}
	_, networks := composeYAMLField(root, "networks")
	if networks == nil {
		return false
	}
	if !literalComposeYAML(networks) {
		return true
	}
	if networks.Kind != yaml.MappingNode {
		return networks.ShortTag() != "!!null"
	}
	for i := 1; i < len(networks.Content); i += 2 {
		_, name := composeYAMLField(networks.Content[i], "name")
		if name != nil && name.ShortTag() == "!!str" {
			switch name.Value {
			case network, "${BERTHY_NETWORK}", "$BERTHY_NETWORK":
				return true
			}
		}
	}
	return false
}

func composeServiceProblems(root *yaml.Node, location manifest.Problem) manifest.Problems {
	if !literalComposeMapping(root) {
		return nil
	}
	_, serviceNodes := composeYAMLField(root, "services")
	if !literalComposeMapping(serviceNodes) {
		return nil
	}
	services := make(map[string]*yaml.Node)
	for i := 0; i < len(serviceNodes.Content); i += 2 {
		services[serviceNodes.Content[i].Value] = serviceNodes.Content[i+1]
	}
	var problems manifest.Problems
	for _, name := range slices.Sorted(maps.Keys(services)) {
		service := services[name]
		if !literalComposeMapping(service) {
			continue
		}
		extends, _ := composeYAMLField(service, "extends")
		_, profiles := composeYAMLField(service, "profiles")
		buildKey, build := composeYAMLField(service, "build")
		_, ports := composeYAMLField(service, "ports")
		// An extending service can inherit a profile and disappear from the agent's configuration.
		if extends != nil || !literalComposeYAML(profiles) || !literalComposeYAML(build) || !literalComposeYAML(ports) {
			continue
		}
		if profiles != nil && profiles.ShortTag() != "!!null" && (profiles.Kind != yaml.SequenceNode || len(profiles.Content) > 0) {
			continue
		}
		if build != nil && build.ShortTag() != "!!null" {
			problems = append(problems, composeProblemAt(location, buildKey, deploy.BuildBlocker(name)))
		}
		if ports == nil || ports.Kind != yaml.SequenceNode {
			continue
		}
		for _, entry := range ports.Content {
			if published := publicComposePort(entry); published != "" {
				problems = append(problems, composeProblemAt(location, entry, deploy.PortBlocker(name, published)))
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

func composeYAMLField(node *yaml.Node, name string) (key, value *yaml.Node) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == name {
			return node.Content[i], node.Content[i+1]
		}
	}
	return nil, nil
}

// literalComposeMapping checks the mapping itself and its keys without reading its values.
func literalComposeMapping(node *yaml.Node) bool {
	if node == nil || node.Kind != yaml.MappingNode || node.Style&yaml.TaggedStyle != 0 {
		return false
	}
	seen := make(map[string]bool)
	for i := 0; i < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode || key.Style&yaml.TaggedStyle != 0 || key.ShortTag() != "!!str" || seen[key.Value] {
			return false
		}
		seen[key.Value] = true
	}
	return true
}

func literalComposeYAML(node *yaml.Node) bool {
	if node == nil {
		return true
	}
	if node.Kind == yaml.AliasNode || node.Style&yaml.TaggedStyle != 0 || node.Kind == yaml.MappingNode && !literalComposeMapping(node) {
		return false
	}
	for _, child := range node.Content {
		if !literalComposeYAML(child) {
			return false
		}
	}
	return true
}

// yaml.v3 omits TaggedStyle for the bare ! tag. Recover the marker from the node's source position.
func markComposeBareTags(content string, roots []*yaml.Node) {
	if !strings.Contains(content, "!") {
		return
	}
	content = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(strings.TrimPrefix(content, "\ufeff"))
	rawLines := strings.Split(content, "\n")
	lines := make([][]rune, len(rawLines))
	for i, line := range rawLines {
		lines[i] = []rune(line)
	}
	var visit func(*yaml.Node)
	visit = func(node *yaml.Node) {
		row, col := node.Line-1, node.Column-1
		if row >= 0 && row < len(lines) && col >= 0 && col < len(lines[row]) && node.Style&yaml.TaggedStyle == 0 {
			tail := lines[row][col:]
			if tail[0] == '&' && node.Anchor != "" {
				afterAnchor := 1 + utf8.RuneCountInString(node.Anchor)
				if afterAnchor <= len(tail) {
					tail = tail[afterAnchor:]
					for ; row < len(lines); row++ {
						i := slices.IndexFunc(tail, func(r rune) bool { return !unicode.IsSpace(r) })
						if i >= 0 && tail[i] != '#' {
							tail = tail[i:]
							break
						}
						tail = nil
						if row+1 < len(lines) {
							tail = lines[row+1]
						}
					}
				}
			}
			if len(tail) > 0 && tail[0] == '!' {
				node.Style |= yaml.TaggedStyle
			}
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	for _, root := range roots {
		visit(root)
	}
}

var composePublishedPort = regexp.MustCompile(`^[0-9]{1,5}(-[0-9]{1,5})?$`)

func publicComposePort(entry *yaml.Node) string {
	if composePortInterpolates(entry) {
		return ""
	}
	var host, published string
	switch entry.Kind {
	case yaml.ScalarNode:
		if entry.ShortTag() != "!!str" {
			return ""
		}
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
		_, port := composeYAMLField(entry, "published")
		if port == nil || (port.ShortTag() != "!!str" && port.ShortTag() != "!!int") {
			return ""
		}
		published = port.Value
		if port.ShortTag() == "!!int" {
			var number int
			if err := port.Decode(&number); err != nil {
				return ""
			}
			published = strconv.Itoa(number)
		}
		if _, ip := composeYAMLField(entry, "host_ip"); ip != nil && ip.ShortTag() != "!!null" {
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

func composePortInterpolates(node *yaml.Node) bool {
	if strings.Contains(node.Value, "$") {
		return true
	}
	for _, child := range node.Content {
		if composePortInterpolates(child) {
			return true
		}
	}
	return false
}
