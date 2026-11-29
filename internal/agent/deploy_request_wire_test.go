package agent

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFullDeployRequestWire(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "api", "testdata", "deploy-requests.json"))
	if err != nil {
		t.Fatal(err)
	}
	var requests map[string]json.RawMessage
	if err := json.Unmarshal(raw, &requests); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(filepath.Join("..", "api", "testdata", "deploy-previews.json"))
	if err != nil {
		t.Fatal(err)
	}
	var previews map[string]string
	if err := json.Unmarshal(raw, &previews); err != nil {
		t.Fatal(err)
	}
	rows := gateRows(t, false)
	for _, kind := range []string{"deploy", "rollback", "restart", "scale", "exec", "run", "prune", "remove", "destroy", "ingress apply"} {
		t.Run(kind, func(t *testing.T) {
			row := rows[kind]
			f := row.fixture(t)
			row.setup(f)
			path := strings.TrimPrefix(row.path, "/")
			w := f.call(row.method, row.path, apAdminToken, string(requests[path]))
			if want := previews[path]; w.Code != http.StatusOK || w.Body.String() != want {
				t.Fatalf("got %d %q, want 200 %q", w.Code, w.Body.String(), want)
			}
		})
	}
}
