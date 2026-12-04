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
	if problems := composeFileProblems(dir, loaded.Manifest); len(problems) > 0 {
		printProblems(errout, problems, !asJSON)
		return 1
	}
	warnings := loaded.Warnings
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

func composeFileProblems(dir string, m *manifest.Manifest) manifest.Problems {
	var problems manifest.Problems
	for _, name := range sortedAppNames(m) {
		app := m.Apps[name]
		if app.Kind == "compose" {
			if problem := composeFileProblem(dir, name, app.File); problem.Message != "" {
				problems = append(problems, problem)
			}
		}
	}
	return problems
}

func composeFileProblem(dir, app, file string) manifest.Problem {
	problem := manifest.Problem{File: file, Path: "apps." + app + ".file"}
	content, err := agentclient.ReadComposeFile(dir, file)
	if err != nil {
		problem.Message = err.Error()
		return problem
	}
	dec := yaml.NewDecoder(strings.NewReader(content))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if err == io.EOF {
			return manifest.Problem{}
		}
		if err != nil {
			problem.Message = "compose file is not valid YAML"
			// The parser exposes a line only in its error text, which can also contain file data.
			if location, ok := strings.CutPrefix(err.Error(), "yaml: line "); ok {
				line, _, _ := strings.Cut(location, ":")
				problem.Line, _ = strconv.Atoi(line) //nolint:errcheck // The location is optional if the parser's format changes.
			}
			return problem
		}
	}
}
