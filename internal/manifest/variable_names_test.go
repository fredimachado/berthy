package manifest

import (
	"reflect"
	"strings"
	"testing"
)

const imageAppWithEnv = `{"project":"demo","network":"demo","apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{}},"env":`

func TestImageAppVariableNamesMayHoldHyphensAndDots(t *testing.T) {
	input := imageAppWithEnv + `{
		"plain":{"services__productdetails-api__http__0":"http://productdetails-api-web:8080","discovery.type":"single-node"},
		"secret":[{"services__product-api__key":"API_KEY"}],
		"template":{"ConnectionStrings__product-db":"mongodb://app:${DB_PASSWORD}@db/app"}
	}}}}`
	m, err := DecodeJSON([]byte(input))
	if err != nil {
		t.Fatal(err)
	}
	want := Env{
		Plain: map[string]string{
			"services__productdetails-api__http__0": "http://productdetails-api-web:8080",
			"discovery.type":                        "single-node",
		},
		Secret:   []SecretVar{{Var: "services__product-api__key", Secret: "API_KEY"}},
		Template: map[string]string{"ConnectionStrings__product-db": "mongodb://app:${DB_PASSWORD}@db/app"},
	}
	if got := m.Apps["api"].Env; !reflect.DeepEqual(got, want) {
		t.Errorf("env = %+v, want %+v", got, want)
	}
}

func TestNamesThatStayStrict(t *testing.T) {
	const invalidEnv = "invalid environment name or value"
	for _, tc := range []struct {
		name, input, message string
	}{
		{"leading hyphen", imageAppWithEnv + `{"plain":{"-x":"x"}}}}}`, invalidEnv},
		{"leading dot", imageAppWithEnv + `{"plain":{".x":"x"}}}}}`, invalidEnv},
		{"leading digit", imageAppWithEnv + `{"plain":{"1x":"x"}}}}}`, invalidEnv},
		{"space", imageAppWithEnv + `{"plain":{"a b":"x"}}}}}`, invalidEnv},
		{"colon", imageAppWithEnv + `{"plain":{"a:b":"x"}}}}}`, invalidEnv},
		{"slash", imageAppWithEnv + `{"plain":{"a/b":"x"}}}}}`, invalidEnv},
		{"non-ASCII", imageAppWithEnv + `{"plain":{"é":"x"}}}}}`, invalidEnv},
		{"reserved prefix", imageAppWithEnv + `{"plain":{"BERTHY_A-B":"x"}}}}}`, "names starting with BERTHY_ are reserved for Berthy"},
		{"short secret with hyphen", secretApp(`["api-key"]`), "invalid secret"},
		{"short secret with dot", secretApp(`["a.b"]`), "invalid secret"},
		{"mapped secret with hyphen", secretApp(`[{"API_KEY":"api-key"}]`), "invalid secret"},
		{"mapped variable with leading hyphen", secretApp(`[{"-x":"API_KEY"}]`), "invalid secret"},
		{"reference with hyphen", imageAppWithEnv + `{"template":{"X":"${api-key}"}}}}}`, "malformed reference"},
		{"reference with dot", imageAppWithEnv + `{"template":{"X":"${a.b}"}}}}}`, "malformed reference"},
		{"declared secret", `{"project":"demo","network":"demo","secrets":{"api-key":{"generate":{"format":"hex","bytes":32}}},` + webApp + `}`, "invalid secret name"},
		{"telemetry headers", `{"project":"demo","network":"demo","telemetry":{"otlp_endpoint":"https://o.example.com","headers_secret":"a-b"},` + webApp + `}`, "invalid telemetry"},
		{"webhook headers", `{"project":"demo","network":"demo","alerts":{"webhook":{"url_secret":"HOOK_URL","headers_secret":"a-b"}},` + webApp + `}`, "headers_secret must name a secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := DecodeJSON([]byte(tc.input))
			if err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Errorf("got %v, want %q", err, tc.message)
			}
		})
	}
}

func TestComposeAppVariableNamesRefuseHyphensAndDots(t *testing.T) {
	ps := loadProblems(t, map[string]string{
		"compose.yml": "services:\n  web:\n    image: alpine:3.20\n",
		"berthy.yml": `project: demo
network: demo
apps:
  shop:
    kind: compose
    file: compose.yml
    env:
      plain:
        discovery.type: single-node
      secret:
        - services__api-x__key: API_KEY
      template:
        ConnectionStrings__shop-db: "x${DB_PASSWORD}"
`,
	})
	const message = "app shop: a Compose app's variable names use only letters, digits and _, because its Compose file reads them as ${NAME}"
	if len(ps) != 3 {
		t.Fatalf("got %+v, want three problems", []Problem(ps))
	}
	for i, want := range []struct {
		path string
		line int
	}{
		{"apps.shop.env.plain.discovery.type", 9},
		{"apps.shop.env.secret.0", 11},
		{"apps.shop.env.template.ConnectionStrings__shop-db", 13},
	} {
		got := ps[i]
		if got.Path != want.path || got.File != "berthy.yml" || got.Line != want.line || got.Message != message {
			t.Errorf("got %s, want berthy.yml line %d, path %s, message %q", got, want.line, want.path, message)
		}
	}
}

func TestComposeAppSecretNamesStayInvalidSecret(t *testing.T) {
	for _, secret := range []string{`["api-key"]`, `[{"API_KEY":"a.b"}]`} {
		input := `{"project":"demo","network":"demo","apps":{"shop":{"kind":"compose","file":"compose.yml","env":{"secret":` + secret + `}}}}`
		_, err := DecodeJSON([]byte(input))
		if err == nil || err.Error() != "app shop: invalid secret" {
			t.Errorf("%s: got %v, want app shop: invalid secret", secret, err)
		}
	}
}
