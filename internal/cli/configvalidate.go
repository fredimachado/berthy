package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"

	"berthy/internal/agentclient"
	"berthy/internal/manifest"

	"go.yaml.in/yaml/v3"
)

func validateConfig(out, errout io.Writer, dir string, asJSON bool, loaded *manifest.Loaded) int {
	if err := checkAliases(loaded.Manifest.Aliases); err != nil {
		fmt.Fprintln(errout, err)
		return 1
	}
	problems, composeWarnings := composeFileDiagnostics(dir, loaded.Manifest)
	if len(problems) > 0 {
		loaded.PlaceProblems(problems)
		printProblems(errout, problems, !asJSON)
		return 1
	}
	warnings := append(loaded.Warnings, composeWarnings...)
	if asJSON {
		if warnings == nil {
			warnings = manifest.Problems{}
		}
		b, _ := json.Marshal(struct { //nolint:errcheck // Problems contain only strings and integers.
			Warnings manifest.Problems `json:"warnings"`
		}{warnings})
		return printResponse(out, errout, b, true)
	}
	printWarnings(errout, warnings)
	fmt.Fprintln(out, styleFor(out, true).paint(toneOK, "manifest valid"))
	return 0
}

func composeFileDiagnostics(dir string, m *manifest.Manifest) (problems, warnings manifest.Problems) {
	for _, name := range sortedAppNames(m) {
		app := m.Apps[name]
		if app.Kind == "compose" {
			appProblems, appWarnings := checkComposeFile(dir, name, app.File)
			problems = append(problems, appProblems...)
			warnings = append(warnings, appWarnings...)
		}
	}
	return problems, warnings
}

func checkComposeFile(dir, app, file string) (manifest.Problems, manifest.Problems) {
	problem := manifest.Problem{File: file, Path: "apps." + app + ".file"}
	content, err := agentclient.ReadComposeFile(dir, file)
	if err != nil {
		problem.File = ""
		problem.Message = err.Error() + ": " + file
		return manifest.Problems{problem}, nil
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	var roots []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if err == io.EOF {
			return composeYAMLDiagnostics(roots, problem)
		}
		if err != nil {
			problem.Message = "compose file is not valid YAML"
			// The parser exposes a line only in its error text, which can also contain file data.
			if location, ok := strings.CutPrefix(err.Error(), "yaml: line "); ok {
				line, _, _ := strings.Cut(location, ":")
				problem.Line, _ = strconv.Atoi(line) //nolint:errcheck // The location is optional if the parser's format changes.
			}
			return manifest.Problems{problem}, nil
		}
		roots = append(roots, doc.Content...)
	}
}
