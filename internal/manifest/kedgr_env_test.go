package manifest

import (
	"strings"
	"testing"
)

// TestKedgrPrefixIsReservedInEveryEnvironmentSlot: a name starting with KEDGR_ belongs to Kedgr, in env.plain and in
// env.secret alike. A name that only contains KEDGR_ is an ordinary name.
func TestKedgrPrefixIsReservedInEveryEnvironmentSlot(t *testing.T) {
	const message = "names starting with KEDGR_ are reserved for Kedgr"
	const app = `"apps":{"api":{"kind":"image","image":"ghcr.io/acme/api","roles":{"web":{}},"env":%s}}`
	reserved := map[string]string{
		"plain":  `{"project":"demo","network":"demo",` + strings.Replace(app, "%s", `{"plain":{"KEDGR_X":"1"}}`, 1) + `}`,
		"secret": `{"project":"demo","network":"demo",` + strings.Replace(app, "%s", `{"secret":["KEDGR_Y"]}`, 1) + `}`,
	}
	for name, input := range reserved {
		if _, err := DecodeJSON([]byte(input)); err == nil || !strings.Contains(err.Error(), message) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ordinary := `{"project":"demo","network":"demo",` + strings.Replace(app, "%s", `{"plain":{"MY_KEDGR_X":"1"}}`, 1) + `}`
	if _, err := DecodeJSON([]byte(ordinary)); err != nil {
		t.Errorf("ordinary name refused: %v", err)
	}
}
