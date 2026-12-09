package manifest

import (
	"slices"
	"testing"
)

// placementBase is a valid manifest with two servers, a and b, and no placement. A test adds its own apps and ingress.
const placementBase = `project: demo
network: demo
servers:
  a:
    ssh: ops@10.0.0.5
  b:
    ssh: ops@10.0.0.6
`

// decodePlacement decodes placementBase followed by body, which holds apps and, when it needs one, ingress.
func decodePlacement(t *testing.T, body string) (*Manifest, error) {
	t.Helper()
	return decodeDoc(yamlDoc(t, placementBase+body))
}

func mustPlacement(t *testing.T, body string) *Manifest {
	t.Helper()
	m, err := decodePlacement(t, body)
	if err != nil {
		t.Fatalf("the manifest is refused: %v", err)
	}
	return m
}

func TestRoleWhereResolves(t *testing.T) {
	m := mustPlacement(t, `apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    placement:
      server: a
    roles:
      web:
        placement:
          labels:
            tier: web
      worker: {}
      pinned:
        placement:
          server: b
  plain:
    kind: image
    image: ghcr.io/acme/plain
    roles:
      main:
        volumes: ["cache:/cache"]
  db:
    kind: compose
    file: db.yml
    placement:
      server: b
ingress:
  cloudflare:
    account_id: abc
    api_token_secret: CF_TOKEN
    image: cloudflare/cloudflared:2026.11.0
    placement:
      labels:
        tier: edge
      every_server: true
`)
	for _, c := range []struct {
		app, role string
		want      Where
	}{
		{"api", "web", OnLabels{Labels: labelsOf(map[string]string{"tier": "web"})}},
		{"api", "worker", OnServer{Server: "a"}},
		{"api", "pinned", OnServer{Server: "b"}},
		{"plain", "main", Anywhere{}},
		{"db", "", OnServer{Server: "b"}},
		{"db", "postgres", OnServer{Server: "b"}},
	} {
		if got := m.RoleWhere(c.app, c.role); !SameWhere(got, c.want) {
			t.Errorf("RoleWhere(%s, %s) = %#v, want %#v", c.app, c.role, got, c.want)
		}
	}
	if got, want := m.ConnectorWhere(), (EveryServer{Labels: labelsOf(map[string]string{"tier": "edge"})}); !SameWhere(got, want) {
		t.Errorf("ConnectorWhere() = %#v, want %#v", got, want)
	}
	if got, ok := m.VolumeWhere("cache"); !ok || !SameWhere(got, Anywhere{}) {
		t.Errorf("VolumeWhere(cache) = %#v, %v; want Anywhere", got, ok)
	}
	if got, ok := m.VolumeWhere("other"); ok {
		t.Errorf("VolumeWhere(other) = %#v, true; no role mounts it", got)
	}

	bare := mustPlacement(t, `apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    roles:
      web: {}
`)
	if got := bare.ConnectorWhere(); !SameWhere(got, Anywhere{}) {
		t.Errorf("ConnectorWhere() without ingress = %#v, want Anywhere", got)
	}
	if got := bare.RoleWhere("api", "web"); !SameWhere(got, Anywhere{}) {
		t.Errorf("RoleWhere without placement = %#v, want Anywhere", got)
	}
}

func TestSameWhere(t *testing.T) {
	ab := labelsOf(map[string]string{"a": "1", "b": "2"})
	ac := labelsOf(map[string]string{"a": "1", "c": "2"})
	for _, c := range []struct {
		a, b Where
		same bool
	}{
		{Anywhere{}, Anywhere{}, true},
		{OnServer{"a"}, OnServer{"a"}, true},
		{OnServer{"a"}, OnServer{"b"}, false},
		{OnLabels{ab}, OnLabels{labelsOf(map[string]string{"b": "2", "a": "1"})}, true},
		{OnLabels{ab}, OnLabels{ac}, false},
		{OnLabels{ab}, EveryServer{ab}, false},
		{EveryServer{}, EveryServer{}, true},
		{Anywhere{}, OnLabels{ab}, false},
		{OnLabels{ab}, Anywhere{}, false},
	} {
		if got := SameWhere(c.a, c.b); got != c.same {
			t.Errorf("SameWhere(%#v, %#v) = %v", c.a, c.b, got)
		}
	}
}

func TestLabelsAreSortedAndReserved(t *testing.T) {
	m := mustPlacement(t, `apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    placement:
      labels: {b: "1", a: "2"}
    roles:
      web: {}
`)
	w, ok := m.RoleWhere("api", "web").(OnLabels)
	if !ok {
		t.Fatalf("RoleWhere = %#v, want OnLabels", m.RoleWhere("api", "web"))
	}
	if got, want := w.Labels.Pairs(), []LabelPair{{"a", "2"}, {"b", "1"}}; !slices.Equal(got, want) {
		t.Errorf("Pairs() = %v, want %v", got, want)
	}
}
