package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var (
	reHeredocStart    = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z0-9_]+)['"]?`)
	reScenarioScrape  = regexp.MustCompile(`(\.\./scenarios|scenarios/[0-9])`)
	reDockerOrSwarm   = regexp.MustCompile(`(?m)(^|[;&|(\s])(docker|dkr|d\s+(exec|inspect|ps|service|volume|container|network|node|images?|run|rm|stop|kill)|[a-z_]*fakeserver|two_servers|start_node|start_agent2|service_spec|record_deploy)\b`)
	reDeployOrMutate  = regexp.MustCompile(`\b(adm|ci|env_cmd|as)\s+[^\n]*\b(deploy|rollback|promote|remove|scale|exec|run|backup|restore|migrate|setup|apply|secret\s+import|secret\s+generate|token\s+create|key\s+rotate|state-backup|state-restore)\b`)
	reFakesOrCluster  = regexp.MustCompile(`(hook_|tg_|s3_|otlp_|fakeserver|setup-v080-fixture\.sh|fakecloudflare|cloudflare_api_url|start_hook|stop_hook|start_s3|two_servers|start_agent2|FS_HOST)`)
	reRealHostSignals = regexp.MustCompile(`(/proc/|mkfs\.ext4|termios|SIGHUP|jsonschema|github\.com/fredimachado/kedgr/releases)`)
	reMockHTTPResp    = regexp.MustCompile(`send_response\(403\)|class\s+PSProxy`)
)

// analyzeE2E scans test/e2e/scenarios/*.sh and test/e2e harness test scripts
// for low-value e2e scenarios and dead or self-scraping harness tests.
func analyzeE2E() ([]Finding, int, error) {
	e2eRoot := filepath.Join("test", "e2e")
	if _, err := os.Stat(e2eRoot); err != nil {
		return nil, 0, nil
	}

	ciText, err := readWorkflowTexts()
	if err != nil {
		return nil, 0, err
	}

	scenarioPaths, err := filepath.Glob(filepath.Join(e2eRoot, "scenarios", "*.sh"))
	if err != nil {
		return nil, 0, err
	}
	sort.Strings(scenarioPaths)

	scenarioContents := map[string]string{}
	for _, p := range scenarioPaths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, 0, err
		}
		scenarioContents[filepath.ToSlash(p)] = string(b)
	}

	var findings []Finding
	total := 0

	// 1. Audit test/e2e/scenarios/*.sh
	for _, p := range scenarioPaths {
		rel := filepath.ToSlash(p)
		raw := scenarioContents[rel]
		total++
		rules, details := evaluateE2EScenario(rel, raw, scenarioContents)
		if len(rules) == 0 {
			continue
		}
		lines := countLines(raw)
		findings = append(findings, Finding{
			File:    rel,
			Line:    1,
			EndLine: lines,
			Package: "test/e2e/scenarios",
			Name:    strings.TrimSuffix(filepath.Base(rel), ".sh"),
			Lines:   lines,
			Rules:   rules,
			Detail:  strings.Join(details, "; "),
		})
	}

	// 2. Audit standalone harness test scripts under test/e2e/test-*.sh and test/e2e/tests/*
	var harnessTests []string
	topTests, err := filepath.Glob(filepath.Join(e2eRoot, "test-*.sh"))
	if err != nil {
		return nil, 0, err
	}
	harnessTests = append(harnessTests, topTests...)
	subSh, err := filepath.Glob(filepath.Join(e2eRoot, "tests", "*.sh"))
	if err != nil {
		return nil, 0, err
	}
	harnessTests = append(harnessTests, subSh...)
	subPy, err := filepath.Glob(filepath.Join(e2eRoot, "tests", "*.py"))
	if err != nil {
		return nil, 0, err
	}
	harnessTests = append(harnessTests, subPy...)
	sort.Strings(harnessTests)

	for _, p := range harnessTests {
		rel := filepath.ToSlash(p)
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, 0, err
		}
		raw := string(b)
		total++
		rules, details := evaluateE2EHarnessTest(rel, raw, ciText)
		if len(rules) == 0 {
			continue
		}
		lines := countLines(raw)
		findings = append(findings, Finding{
			File:    rel,
			Line:    1,
			EndLine: lines,
			Package: "test/e2e/tests",
			Name:    filepath.Base(rel),
			Lines:   lines,
			Rules:   rules,
			Detail:  strings.Join(details, "; "),
		})
	}

	return findings, total, nil
}

func evaluateE2EScenario(rel, raw string, allScenarios map[string]string) ([]string, []string) {
	var rules []string
	var details []string
	add := func(rule, detail string) {
		for _, r := range rules {
			if r == rule {
				return
			}
		}
		rules = append(rules, rule)
		if detail != "" {
			details = append(details, detail)
		}
	}

	code := stripShellHeredocsAndComments(raw)

	// E1: Scenario tests the e2e harness/fixture itself (calls purge_fixture or fixture_self_test).
	if strings.Contains(code, "purge_fixture") || strings.Contains(code, "fixture_self_test") {
		add("e2e-harness-self-test", "tests e2e harness fixture helpers rather than production behavior")
	}

	// E2: Scenario uses a Python HTTP proxy synthesizing mock error/stall responses (403 / PSProxy)
	// to test client retry/error/SIGINT logic already covered in Go unit tests.
	if strings.Contains(raw, "BaseHTTPRequestHandler") && reMockHTTPResp.MatchString(raw) {
		add("e2e-mock-proxy-retry", "uses a mock Python HTTP proxy for client retry/error/SIGINT paths covered by unit tests")
	}

	// E3: Purely offline / no-Docker / no-Swarm / no-fakes / no-host-kernel scenario.
	hasDocker := reDockerOrSwarm.MatchString(code)
	hasDeployOrMut := reDeployOrMutate.MatchString(code)
	hasFakes := reFakesOrCluster.MatchString(code)
	hasHost := reRealHostSignals.MatchString(raw)

	if !hasDocker && !hasDeployOrMut && !hasFakes && !hasHost && !strings.Contains(code, "add_environment") {
		add("e2e-offline-or-no-docker", "exercises no Docker/Swarm/fakes/host-kernel behavior; covered by Go unit tests")
	}

	// E4: Stops the agent solely to test offline validation or closed-port connection errors without
	// ever deploying or inspecting Docker/fakes.
	if strings.Contains(code, "stop_agent") && !hasFakes && !hasHost &&
		!strings.Contains(code, "start_agent") && !strings.Contains(code, "add_environment") &&
		!strings.Contains(code, "service_spec") && !strings.Contains(raw, "state.db") {
		add("e2e-offline-or-no-docker", "stops agent to test offline validation or closed-port errors covered by Go unit tests")
	}

	// E5: Deploys a minimal baseline app purely to exercise CLI-side config resolution,
	// --detailed-exitcode mapping, HTTP/SQLite authorization parity, or single-node server list
	// already covered by unit tests and multi-server scenarios.
	if !hasFakes && !hasHost && !strings.Contains(code, "add_environment") {
		if strings.Contains(code, "XDG_CONFIG_HOME") && strings.Contains(code, "KEDGR_CONFIG") && countLines(raw) <= 60 {
			add("e2e-cli-unit-duplicate", "tests CLI config-path lookup covered by internal/cli/configdefault_test.go")
		}
		if strings.Contains(code, "--detailed-exitcode") && !strings.Contains(raw, "compose") && countLines(raw) <= 80 {
			add("e2e-cli-unit-duplicate", "tests CLI --detailed-exitcode mapping covered by internal/cli/deploy_field_diff_test.go and 24-deploy-diff.sh")
		}
		if strings.Contains(code, "authorization deploy") {
			add("e2e-cli-unit-duplicate", "tests HTTP/SQLite authorization parity already exhaustively covered in internal/agent/authorization_test.go")
		}
		if strings.Contains(code, "adm server list") && !strings.Contains(code, "two_servers") && !strings.Contains(code, "start_node") && !strings.Contains(code, "fakeserver") {
			add("e2e-subsumed-by-peer", "single-node server list/ps/exec/logs subsumed by 103-remote-host.sh and internal/cli/server_test.go")
		}
	}

	// E6: Subsumed hosted-environment discovery scenario whose exact multi-env picker assertion
	// is already performed by a richer fleet-picker scenario (91-fleet-picker.sh) plus 36-hosted-environments.sh.
	if strings.Contains(code, "add_environment") && strings.Contains(raw, "add it with kedgr context add") && !hasDocker && !hasDeployOrMut {
		for peerPath, peerRaw := range allScenarios {
			if peerPath == rel {
				continue
			}
			if strings.Contains(peerRaw, "add it with kedgr context add") && len(peerRaw) > len(raw)*2 {
				add("e2e-subsumed-by-peer", fmt.Sprintf("subsumed by %s and 36-hosted-environments.sh", peerPath))
				break
			}
		}
	}

	return rules, details
}

func evaluateE2EHarnessTest(rel, raw, ciText string) ([]string, []string) {
	var rules []string
	var details []string

	// Dead/orphaned harness test script not invoked by CI workflows.
	if !strings.Contains(ciText, rel) {
		rules = append(rules, "e2e-dead-harness-script")
		details = append(details, "not invoked by any GitHub Actions workflow")
	}

	// Harness test that scrapes bash/python code out of a real scenario file to unit-test the scenario itself.
	if reScenarioScrape.MatchString(raw) && !strings.Contains(raw, "$fixture/scenarios/") &&
		(strings.Contains(raw, "sed -n") || strings.Contains(raw, "re.search")) {
		rules = append(rules, "e2e-scenario-source-scraper")
		details = append(details, "scrapes code from a scenario file to unit-test scenario-local helpers")
	}

	return rules, details
}

func readWorkflowTexts() (string, error) {
	paths, err := filepath.Glob(filepath.Join(".github", "workflows", "*.yml"))
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return "", err
		}
		b.Write(data)
		b.WriteByte('\n')
	}
	return b.String(), nil
}

func stripShellHeredocsAndComments(raw string) string {
	lines := strings.Split(raw, "\n")
	var out []string
	for i := 0; i < len(lines); i++ {
		line := strings.TrimRight(lines[i], "\r")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := reHeredocStart.FindStringSubmatch(line); m != nil {
			out = append(out, line)
			delim := m[1]
			for i++; i < len(lines); i++ {
				if strings.TrimSpace(strings.TrimRight(lines[i], "\r")) == delim {
					break
				}
			}
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	return strings.Count(s, "\n") + 1
}
