package setuptest

import "strings"

// resolveHeader begins setup's script that asks the server for the canonical form of the agent's paths.
const resolveHeader = "# resolve agent paths\nset -eu\n"

// ResolvedPaths lists the paths a resolve script asks realpath -m about, in order.
func ResolvedPaths(script string) []string {
	var paths []string
	for _, line := range strings.Split(script, "\n") {
		if quoted, ok := strings.CutPrefix(line, "realpath -zm -- "); ok {
			paths = append(paths, strings.ReplaceAll(strings.TrimSuffix(strings.TrimPrefix(quoted, "'"), "'"), `'\''`, "'"))
		}
	}
	return paths
}

// IsResolveScript reports whether script is the resolve script and runs nothing but realpath -m, which changes nothing.
func IsResolveScript(script string) bool {
	body, ok := strings.CutPrefix(script, resolveHeader)
	if !ok || !strings.HasSuffix(body, "\n") {
		return false
	}
	for _, line := range strings.Split(strings.TrimSuffix(body, "\n"), "\n") {
		if !strings.HasPrefix(line, "realpath -zm -- '") || !strings.HasSuffix(line, "'") {
			return false
		}
	}
	return true
}

// RealpathAnswer is what a server prints for a resolve script when resolve stands for its symlinks: each answer ends with NUL.
// A nil resolve leaves every path as it is.
func RealpathAnswer(script string, resolve func(string) string) []byte {
	var out []byte
	for _, p := range ResolvedPaths(script) {
		if resolve != nil {
			p = resolve(p)
		}
		out = append(append(out, p...), 0)
	}
	return out
}
