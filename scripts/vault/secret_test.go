package vault

import (
	"encoding/hex"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"kedgr/scripts/vault/internal/fake"
)

const secretsNoteName = "kedgr shop/prod secrets"

func hiddenField(name, value string) map[string]any {
	return map[string]any{"name": name, "value": value, "type": float64(1)}
}

// secretsNote builds a personal Secure Note as bw lists it.
func secretsNote(id string, fields ...map[string]any) map[string]any {
	list := make([]any, len(fields))
	for i, field := range fields {
		list[i] = field
	}
	return map[string]any{
		"id": id, "name": secretsNoteName, "type": float64(2), "reprompt": float64(1),
		"secureNote": map[string]any{"type": float64(0)}, "fields": list,
		"notes": "Copies of the secrets of the Kedgr environment shop/prod, one hidden field per secret, named after the Kedgr secret. Change a value here first, then store it in Kedgr.",
	}
}

func randomValue() string { return hex.EncodeToString(randomKey(32)) }

func newSecretEnv(t *testing.T, items ...map[string]any) *env {
	t.Helper()
	return newEnv(t, fakeState{Items: items, Kedgr: fake.Kedgr{Project: "shop"}})
}

// runSecret runs one secret command and checks that no field value of the seeded vault
// reaches a bw or kedgr argument, stdout or stderr. env.run reports the fakes' violations,
// which include a value or canary in a child's environment.
func (e *env) runSecret(t *testing.T, s script, args ...string) runResult {
	t.Helper()
	var values []string
	for _, item := range e.readState(t).Items {
		fields, _ := item["fields"].([]any)
		for _, entry := range fields {
			field, _ := entry.(map[string]any)
			if value, _ := field["value"].(string); value != "" {
				values = append(values, value)
			}
		}
	}
	got := e.run(t, s, args...)
	for i, value := range values {
		if strings.Contains(got.stdout, value) || strings.Contains(got.stderr, value) {
			t.Errorf("field value %d leaked in script output", i+1)
		}
		for j, call := range got.calls {
			for k, arg := range call.Args {
				if strings.Contains(arg, value) {
					t.Errorf("field value %d leaked in %s call %d argument %d", i+1, call.Tool, j+1, k+1)
				}
			}
		}
	}
	return got
}

func toolCalls(calls []fakeCall, tool string, prefix ...string) int {
	count := 0
	for _, call := range calls {
		args := slices.DeleteFunc(slices.Clone(call.Args), func(arg string) bool { return arg == "--nointeraction" })
		if call.Tool == tool && len(args) >= len(prefix) && slices.Equal(args[:len(prefix)], prefix) {
			count++
		}
	}
	return count
}

func checkNoVaultWrite(t *testing.T, got runResult) {
	t.Helper()
	for _, command := range []string{"create", "edit", "delete"} {
		if n := toolCalls(got.calls, "bw", command); n != 0 {
			t.Errorf("%d bw %s calls; want none: %v", n, command, got.calls)
		}
	}
}

func checkSent(t *testing.T, got runResult, value string, args ...string) {
	t.Helper()
	if got.code != 0 || got.stdout != "" || got.stderr != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 0 and no output", got.code, got.stdout, got.stderr)
	}
	received := got.state.Kedgr.Received
	if len(received) != 1 || !slices.Equal(received[0].Args, args) {
		t.Fatalf("kedgr secret set calls %+v; want one with args %q", received, args)
	}
	if fake.TrimLine(received[0].Stdin) != value {
		t.Fatalf("kedgr read %d bytes; want the %d-byte vault value", len(fake.TrimLine(received[0].Stdin)), len(value))
	}
	checkNoVaultWrite(t, got)
}

func checkSecretRefused(t *testing.T, got runResult, stderr string) {
	t.Helper()
	if got.code != 1 || got.stdout != "" || got.stderr != stderr {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, stderr %q", got.code, got.stdout, got.stderr, stderr)
	}
	if n := toolCalls(got.calls, "kedgr", "secret", "set"); n != 0 {
		t.Fatalf("%d kedgr secret set calls; want none", n)
	}
	checkNoVaultWrite(t, got)
}

func TestFromVaultSendsTheVaultValue(t *testing.T) {
	t.Parallel()
	testKeysScripts(t, func(t *testing.T, s script) {
		// Quotes, $, % and ! would break a value that crossed a command line or a cmd.exe shim.
		value := `p@ss "w0rd" $HOME 'q' %PATH% !x! ^&|<> é ` + randomValue()
		e := newSecretEnv(t, secretsNote("note-1", hiddenField("A", randomValue()), hiddenField("B", value)))
		got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
		checkSent(t, got, value, "secret", "set", "B", "-e", "prod", "--project", "shop")
		if n := toolCalls(got.calls, "kedgr", "context", "current", "-e", "prod", "--json"); n != 1 {
			t.Errorf("%d kedgr context current calls; want 1: %v", n, got.calls)
		}
	})
}

func TestFromVaultPassesRegistry(t *testing.T) {
	t.Parallel()
	testKeysScripts(t, func(t *testing.T, s script) {
		value := randomValue()
		e := newSecretEnv(t, secretsNote("note-1", hiddenField("REGISTRY_PASSWORD", value)))
		got := e.runSecret(t, s, "secret", "from-vault", "REGISTRY_PASSWORD", "-e", "prod", "--registry", "ghcr.io")
		checkSent(t, got, value, "secret", "set", "REGISTRY_PASSWORD", "-e", "prod", "--project", "shop", "--registry", "ghcr.io")
	})
}

func TestFromVaultRefusals(t *testing.T) {
	t.Parallel()
	const note = `"` + secretsNoteName + `"`
	organization := secretsNote("note-1", hiddenField("B", randomValue()))
	organization["organizationId"] = "org-1"
	login := secretsNote("note-1", hiddenField("B", randomValue()))
	login["type"] = float64(1)
	for _, tc := range []struct {
		name   string
		items  []map[string]any
		stderr string
	}{
		{"no note", nil, "the vault has no item named " + note},
		{"NAME absent", []map[string]any{secretsNote("note-1", hiddenField("A", randomValue()))}, "B is not in " + note},
		{"NAME twice", []map[string]any{secretsNote("note-1", hiddenField("B", randomValue()), hiddenField("B", randomValue()))},
			note + " has 2 fields named B"},
		{"empty value", []map[string]any{secretsNote("note-1", hiddenField("B", ""))}, "the vault's value of B is empty"},
		{"line break", []map[string]any{secretsNote("note-1", hiddenField("B", "a\nb"))},
			"the vault's value of B has a line break: a Compose app cannot take one"},
		{"duplicate note", []map[string]any{
			secretsNote("note-1", hiddenField("B", randomValue())), secretsNote("note-2", hiddenField("B", randomValue())),
		}, "the vault has 2 items named " + note},
		{"login item", []map[string]any{login}, "the vault item " + note + " is not a personal Secure Note"},
		{"organization note", []map[string]any{organization}, "the vault item " + note + " is not a personal Secure Note"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newSecretEnv(t, tc.items...)
				got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
				checkSecretRefused(t, got, "kedgr-vault: "+tc.stderr+"\n")
			})
		})
	}
}

func TestFromVaultSizeBoundary(t *testing.T) {
	t.Parallel()
	const tooLong = "kedgr-vault: the vault's value of B is longer than 65536 bytes\n"
	for _, tc := range []struct {
		name  string
		value string
		sent  bool
	}{
		{"65536 bytes", strings.Repeat("x", 65536), true},
		{"65537 bytes", strings.Repeat("x", 65537), false},
		{"65536 bytes multi-byte", strings.Repeat("é", 32768), true},
		{"65537 bytes multi-byte", strings.Repeat("é", 32768) + "a", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newSecretEnv(t, secretsNote("note-1", hiddenField("B", tc.value)))
				got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
				if tc.sent {
					checkSent(t, got, tc.value, "secret", "set", "B", "-e", "prod", "--project", "shop")
				} else {
					checkSecretRefused(t, got, tooLong)
				}
			})
		})
	}
}

func TestFromVaultRefusesTunnelToken(t *testing.T) {
	t.Parallel()
	testKeysScripts(t, func(t *testing.T, s script) {
		e := newSecretEnv(t, secretsNote("note-1", hiddenField("TUNNEL_TOKEN", randomValue())))
		before := e.readState(t).Items
		got := e.runSecret(t, s, "secret", "from-vault", "TUNNEL_TOKEN", "-e", "prod")
		const want = "kedgr-vault: TUNNEL_TOKEN is reserved for managed ingress\n" + usage
		if got.code != 2 || got.stdout != "" || got.stderr != want || len(got.calls) != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q, calls %v; want exit 2, stderr %q, no calls",
				got.code, got.stdout, got.stderr, got.calls, want)
		}
		if !reflect.DeepEqual(got.state.Items, before) {
			t.Fatalf("items changed: %v", got.state.Items)
		}
	})
}

func TestFromVaultKedgrFails(t *testing.T) {
	t.Parallel()
	testKeysScripts(t, func(t *testing.T, s script) {
		value := randomValue()
		e := newEnv(t, fakeState{
			Items: []map[string]any{secretsNote("note-1", hiddenField("B", value))},
			Kedgr: fake.Kedgr{Project: "shop", FailSet: true},
		})
		got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
		const want = "agent connection failed at 127.0.0.1:1: connection refused\n" +
			"kedgr-vault: kedgr secret set failed with exit 1\n"
		if got.code != 1 || got.stdout != "" || got.stderr != want {
			t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, stderr %q", got.code, got.stdout, got.stderr, want)
		}
		if received := got.state.Kedgr.Received; len(received) != 1 || fake.TrimLine(received[0].Stdin) != value {
			t.Fatalf("kedgr secret set calls %d; want one with the vault value", len(received))
		}
		checkNoVaultWrite(t, got)
	})
}

func TestFromVaultNeedsAProject(t *testing.T) {
	t.Parallel()
	const choose = "kedgr-vault: kedgr could not choose the project for -e prod: run this from the project folder\n"
	for _, tc := range []struct{ name, project, stderr string }{
		{"no project", "", "no project for this environment\n" + choose},
		{"invalid project", "Shop.Name", choose},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newEnv(t, fakeState{
					Items: []map[string]any{secretsNote("note-1", hiddenField("B", randomValue()))},
					Kedgr: fake.Kedgr{Project: tc.project},
				})
				got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
				if got.code != 1 || got.stdout != "" || got.stderr != tc.stderr {
					t.Fatalf("exit %d, stdout %q, stderr %q; want exit 1, stderr %q", got.code, got.stdout, got.stderr, tc.stderr)
				}
				if n := toolCalls(got.calls, "bw"); n != 0 {
					t.Fatalf("%d bw calls; want none before the project is known: %v", n, got.calls)
				}
				if n := toolCalls(got.calls, "kedgr", "secret"); n != 0 {
					t.Fatalf("%d kedgr secret calls; want none", n)
				}
			})
		})
	}
}

func TestFromVaultUsage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, diagnostic string // diagnostic, when set, is the exact first stderr line
		args             []string
	}{
		{"no NAME", "", []string{"secret", "from-vault", "-e", "prod"}},
		{"invalid NAME", "", []string{"secret", "from-vault", "1BAD", "-e", "prod"}},
		{"no -e", "", []string{"secret", "from-vault", "B"}},
		{"registry flag as value", "kedgr-vault: --registry needs a value\n",
			[]string{"secret", "from-vault", "B", "-e", "prod", "--registry", "--replace"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testKeysScripts(t, func(t *testing.T, s script) {
				e := newSecretEnv(t, secretsNote("note-1", hiddenField("B", randomValue())))
				got := e.runSecret(t, s, tc.args...)
				if got.code != 2 || got.stdout != "" || !strings.HasPrefix(got.stderr, "kedgr-vault: ") ||
					!strings.HasSuffix(got.stderr, "\n"+usage) || len(got.calls) != 0 ||
					(tc.diagnostic != "" && got.stderr != tc.diagnostic+usage) {
					t.Fatalf("exit %d, stdout %q, stderr %q, calls %v", got.code, got.stdout, got.stderr, got.calls)
				}
			})
		})
	}
	t.Run("help", func(t *testing.T) {
		t.Parallel()
		testKeysScripts(t, func(t *testing.T, s script) {
			got := newSecretEnv(t).runSecret(t, s, "secret", "from-vault", "--help")
			if got.code != 0 || got.stdout != usage || got.stderr != "" || len(got.calls) != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q, calls %v", got.code, got.stdout, got.stderr, got.calls)
			}
		})
	})
}

var (
	shellUnset    = regexp.MustCompile(`(?m)^unset ((?:[^\n]*\\\n)*[^\n]*)$`)
	shellComment  = regexp.MustCompile(`(?m)^[ \t]*#.*$`)
	shellAssigned = regexp.MustCompile(`(?m)(?:^|[\s;&|({])([a-z_][a-z0-9_]*)=|^[ \t]*for ([a-z_][a-z0-9_]*)\b`)
)

func TestShellUnsetsInheritedVariables(t *testing.T) {
	t.Parallel()
	ran := false
	for _, s := range scripts(t) {
		if s.name != "sh" {
			continue
		}
		ran = true
		source, err := os.ReadFile("kedgr-vault.sh")
		if err != nil {
			t.Fatal(err)
		}
		match := shellUnset.FindSubmatch(source)
		if match == nil {
			t.Fatal("kedgr-vault.sh has no top unset list")
		}
		unset := strings.Fields(strings.ReplaceAll(string(match[1]), "\\\n", " "))
		names := slices.Clone(unset)
		// The list must cover every name the script assigns, or that name keeps an inherited export.
		code := shellComment.ReplaceAllString(string(source), "")
		for _, m := range shellAssigned.FindAllStringSubmatch(code, -1) {
			if name := m[1] + m[2]; !slices.Contains(unset, name) {
				t.Errorf("kedgr-vault.sh assigns %s, which the top unset list misses", name)
				names = append(names, name)
			}
		}
		const canary = "kedgr-vault-canary"
		value := randomValue()
		e := newEnv(t, fakeState{
			Canary: canary,
			Items:  []map[string]any{secretsNote("note-1", hiddenField("B", value))},
			Kedgr:  fake.Kedgr{Project: "shop"},
		})
		for _, name := range names {
			// The upper-case names are bw and locale settings, which TestInheritedBwOutputVariables covers.
			if strings.ToLower(name) == name {
				e.extra[name] = canary + "-" + name
			}
		}
		got := e.runSecret(t, s, "secret", "from-vault", "B", "-e", "prod")
		checkSent(t, got, value, "secret", "set", "B", "-e", "prod", "--project", "shop")
	}
	if !ran {
		t.Skip("sh is unavailable")
	}
}
