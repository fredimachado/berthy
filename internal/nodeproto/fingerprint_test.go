package nodeproto_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"kedgr/internal/metrics"
	"kedgr/internal/nodeproto"
)

// fingerprints pins what each protocol means: its Routes, Fault values and the JSON shapes of its answers. Once a release
// ships the fingerprint of a protocol, a change to any of them needs Protocol+1 and a new entry here; until then the commit
// that changes them updates the entry.
var fingerprints = map[int]string{
	1: "845077e6a36b26ff552a32561bdfae238b8b2186fb2632a187cb4daa68897572",
}

// fingerprintRoutes holds the Routes of each earlier protocol. The agent accepts a node one protocol behind, so Routes stays
// a superset of fingerprintRoutes[Protocol-1]. Protocol 0 had no routes; 4d adds the Routes of protocol 1 here.
var fingerprintRoutes = map[int][]nodeproto.Route{
	0: nil,
}

func TestProtocolFingerprint(t *testing.T) {
	want, ok := fingerprints[nodeproto.Protocol]
	if !ok {
		t.Fatalf("no pinned fingerprint for protocol %d", nodeproto.Protocol)
	}
	if got := protocolFingerprint(t); got != want {
		t.Errorf("protocol %d fingerprint = %s, pinned %s: a change to Routes, Fault or an answer's JSON shape needs a new protocol once the pinned one has shipped", nodeproto.Protocol, got, want)
	}
	earlier, ok := fingerprintRoutes[nodeproto.Protocol-1]
	if !ok {
		t.Fatalf("no routes kept for protocol %d", nodeproto.Protocol-1)
	}
	for _, r := range earlier {
		if !slices.ContainsFunc(nodeproto.Routes, func(x nodeproto.Route) bool { return reflect.DeepEqual(x, r) }) {
			t.Errorf("Routes dropped %+v of protocol %d, which the agent still accepts", r, nodeproto.Protocol-1)
		}
	}
}

// protocolFingerprint is the SHA-256 of Routes, every Fault constant the package declares, and the JSON shapes of Hello,
// ErrorBody and metrics.Host.
func protocolFingerprint(t *testing.T) string {
	t.Helper()
	routes, err := json.Marshal(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "routes %s\nfaults %s\n", routes, strings.Join(faultValues(t), ","))
	for _, v := range []any{nodeproto.Hello{}, nodeproto.ErrorBody{}, metrics.Host{}} {
		fmt.Fprintf(&b, "%T %s\n", v, jsonShape(reflect.TypeOf(v)))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// faultValues reads every constant of type Fault from the package source, so a new Fault changes the fingerprint even
// though Go cannot list a type's constants.
func faultValues(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	var values []string
	fset := token.NewFileSet()
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, s := range g.Specs {
				v := s.(*ast.ValueSpec)
				if typ, ok := v.Type.(*ast.Ident); !ok || typ.Name != "Fault" {
					continue
				}
				for i, n := range v.Names {
					lit, ok := v.Values[i].(*ast.BasicLit)
					if !ok {
						t.Fatalf("Fault %s is not a string literal", n.Name)
					}
					s, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatal(err)
					}
					values = append(values, n.Name+"="+s)
				}
			}
		}
	}
	if len(values) == 0 {
		t.Fatal("found no Fault constants")
	}
	slices.Sort(values)
	return values
}

// jsonShape describes what encoding/json makes of t: each struct field's JSON key and options, and the shape of its value.
func jsonShape(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + jsonShape(t.Elem())
	case reflect.Slice, reflect.Array:
		return "[]" + jsonShape(t.Elem())
	case reflect.Map:
		return "map[" + jsonShape(t.Key()) + "]" + jsonShape(t.Elem())
	case reflect.Struct:
		var b strings.Builder
		b.WriteString("{")
		for i := range t.NumField() {
			f := t.Field(i)
			tag := f.Tag.Get("json")
			if !f.IsExported() || tag == "-" {
				continue
			}
			if tag == "" || strings.HasPrefix(tag, ",") {
				tag = f.Name + tag
			}
			fmt.Fprintf(&b, "%s:%s;", tag, jsonShape(f.Type))
		}
		return b.String() + "}"
	}
	return t.Kind().String()
}
