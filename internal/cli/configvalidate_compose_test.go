package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/manifest"
)

const validateComposeNetwork = "networks:\n  app:\n    external: true\n    name: ${BERTHY_NETWORK}\n"

func runComposeValidation(t *testing.T, file string, flags ...string) (int, string, string) {
	t.Helper()
	dir := writeComposeProject(t, composeManifest, file)
	t.Setenv("BERTHY_CONFIG", filepath.Join(dir, "config.json"))
	return runCLI(append([]string{"config", "validate", "-e", "prod", "--manifest-dir", dir}, flags...)...)
}

func TestConfigValidateComposeBuild(t *testing.T) {
	for _, tc := range []struct {
		build string
		want  string
	}{
		{"build: .\n", "compose.yaml:4:5: apps.db.file: service database builds an image; Compose apps deploy images only\n1 problem\n"},
		{"build: null\n", ""},
		{"build: !reset null\n", ""},
		{"build: !reset .\n", ""},
		{"build: .\n    profiles: [inactive]\n", ""},
	} {
		t.Run(strings.TrimSpace(tc.build), func(t *testing.T) {
			code, out, errs := runComposeValidation(t, "services:\n  database:\n    image: postgres:16\n    "+tc.build+validateComposeNetwork)
			if tc.want == "" {
				if code != 0 || out != "manifest valid\n" || errs != "" {
					t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
				}
			} else if code != 1 || out != "" || errs != tc.want {
				t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, tc.want)
			}
		})
	}
}

func TestConfigValidateComposeExtends(t *testing.T) {
	for _, extends := range []string{"base", "{service: base}", "{service: base, file: base.yml}"} {
		t.Run(extends, func(t *testing.T) {
			file := "services:\n  base:\n    image: postgres:16\n    profiles: [dev]\n" +
				"  db:\n    extends: " + extends + "\n    build: .\n    ports: ['5432:5432']\n" +
				"  web:\n    image: nginx\n" + validateComposeNetwork
			code, out, errs := runComposeValidation(t, file)
			if code != 0 || out != "manifest valid\n" || errs != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
			}
		})
	}
}

func TestConfigValidateComposeMergedServices(t *testing.T) {
	for _, tc := range []struct {
		name, defaults, db, location string
	}{
		{"explicit build over merge", "{image: postgres:16}", "{<<: *defaults, build: .}", "3:23"},
		{"inherited build", "{image: postgres:16, build: .}", "{<<: *defaults}", "3:3"},
		{"explicit null overrides build", "{image: postgres:16, build: .}", "{build: null, <<: *defaults}", ""},
		{"inherited inactive profile", "{image: postgres:16, profiles: [dev]}", "{<<: *defaults, build: .}", ""},
		{"explicit empty profiles override merge", "{image: postgres:16, profiles: [dev]}", "{<<: *defaults, profiles: [], build: .}", "3:37"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := "x-defaults: &defaults " + tc.defaults + "\nservices:\n  db: " + tc.db + "\n" + validateComposeNetwork
			code, out, errs := runComposeValidation(t, file)
			if tc.location == "" {
				if code != 0 || out != "manifest valid\n" || errs != "" {
					t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
				}
				return
			}
			want := "compose.yaml:" + tc.location + ": apps.db.file: service db builds an image; Compose apps deploy images only\n1 problem\n"
			if code != 1 || out != "" || errs != want {
				t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, want)
			}
		})
	}
}

func TestConfigValidateComposePorts(t *testing.T) {
	for _, tc := range []struct {
		name, entry, published string
	}{
		{"short", `"5432:5432"`, "5432"},
		{"range", `"8000-8001:80-81"`, "8000-8001"},
		{"udp", `"5432:5432/udp"`, "5432"},
		{"loopback", `"127.0.0.1:5432:5432"`, ""},
		{"private IPv6", `"[fd00::1]:5432:5432"`, ""},
		{"all IPv4", `"0.0.0.0:5432:5432"`, "5432"},
		{"all IPv6", `"[::]:5432:5432"`, "5432"},
		{"container string", `"5432"`, ""},
		{"container number", "5432", ""},
		{"long unset IP", "{target: 5432, published: 5432}", "5432"},
		{"long all IPv4", `{target: 5432, published: "5432", host_ip: 0.0.0.0}`, "5432"},
		{"long all IPv6", `{target: 5432, published: 5432, host_ip: "::"}`, "5432"},
		{"long private IP", "{target: 5432, published: 5432, host_ip: 127.0.0.1}", ""},
		{"long merged private IP", "{target: 5432, published: 5432, <<: {host_ip: 127.0.0.1}}", ""},
		{"long merged public IP", "{target: 5432, published: 5432, <<: {host_ip: 0.0.0.0}}", "5432"},
		{"long explicit IP overrides private", "{host_ip: 0.0.0.0, <<: {host_ip: 127.0.0.1, target: 5432, published: 5432}}", "5432"},
		{"long explicit IP overrides public", "{host_ip: 127.0.0.1, <<: {host_ip: 0.0.0.0, target: 5432, published: 5432}}", ""},
		{"long container only", "{target: 5432}", ""},
		{"interpolated port", `"${PORT}:5432"`, ""},
		{"interpolated host", `"${HOST_IP}:5432:5432"`, ""},
		{"interpolated protocol", `"5432:5432/${PROTOCOL}"`, ""},
		{"interpolated long field", `{target: 5432, published: "5432", protocol: "${PROTOCOL}"}`, ""},
		{"first port only", "\"5432:5432\"\n      - \"5433:5432\"", "5432"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, errs := runComposeValidation(t, "services:\n  database:\n    ports:\n      - "+tc.entry+"\n"+validateComposeNetwork)
			if tc.published == "" {
				if code != 0 || out != "manifest valid\n" || errs != "" {
					t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
				}
				return
			}
			want := "compose.yaml:4:9: apps.db.file: service database publishes port " + tc.published +
				" on all interfaces; bind it to a private address\n1 problem\n"
			if code != 1 || out != "" || errs != want {
				t.Fatalf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, want)
			}
		})
	}
}

func TestConfigValidateComposeMergedNetwork(t *testing.T) {
	file := "x-network: &net {external: true, name: '${BERTHY_NETWORK}'}\n" +
		"services:\n  database:\n    image: postgres:16\nnetworks:\n  default: {<<: *net}\n"
	code, out, errs := runComposeValidation(t, file)
	if code != 0 || out != "manifest valid\n" || errs != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestConfigValidateComposeNetworkWarning(t *testing.T) {
	const file = "services:\n  database:\n    image: postgres:16\n"
	const message = "compose file joins no network named ${BERTHY_NETWORK}: its services cannot reach the environment's other apps by name"
	code, out, errs := runComposeValidation(t, file)
	want := "warning: compose.yaml:1:1: apps.db.file: " + message + "\n"
	if code != 0 || out != "manifest valid\n" || errs != want {
		t.Errorf("exit %d, stdout %q, stderr %q, want stderr %q", code, out, errs, want)
	}
	code, out, errs = runComposeValidation(t, file, "--json")
	var got struct{ Warnings manifest.Problems }
	wantWarning := manifest.Problem{File: "compose.yaml", Line: 1, Column: 1, Path: "apps.db.file", Message: message}
	if err := json.Unmarshal([]byte(out), &got); code != 0 || err != nil || errs != "" || len(got.Warnings) != 1 || got.Warnings[0] != wantWarning {
		t.Errorf("JSON exit %d, stdout %q, stderr %q, decode: %v", code, out, errs, err)
	}
	for _, network := range []string{validateComposeNetwork, strings.ReplaceAll(validateComposeNetwork, "${BERTHY_NETWORK}", "$BERTHY_NETWORK")} {
		code, out, errs := runComposeValidation(t, file+network)
		if code != 0 || out != "manifest valid\n" || errs != "" {
			t.Errorf("network %q: exit %d, stdout %q, stderr %q", network, code, out, errs)
		}
	}
}

func TestConfigValidateComposeDefersMultiDocumentOverrides(t *testing.T) {
	file := "services:\n  database:\n    image: postgres:16\n    build: .\n    ports: ['5432:5432']\n" + validateComposeNetwork +
		"---\nservices:\n  database:\n    build: !reset null\n    ports: !reset []\n"
	code, out, errs := runComposeValidation(t, file)
	if code != 0 || out != "manifest valid\n" || errs != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
	}
}

func TestConfigValidateTodoExample(t *testing.T) {
	t.Setenv("BERTHY_CONFIG", filepath.Join(t.TempDir(), "config.json"))
	dir := filepath.Join("..", "..", "examples", "todo")
	for _, env := range []string{"dev", "prod"} {
		t.Run(env, func(t *testing.T) {
			code, out, errs := runCLI("config", "validate", "-e", env, "--manifest-dir", dir)
			if code != 0 || out != "manifest valid\n" || errs != "" {
				t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errs)
			}
		})
	}
}
