package nodeproto_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/constant"
	"go/types"
	"reflect"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"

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

// faultValues lists every constant of the package whose resolved type is Fault, with its value, so a new Fault changes
// the fingerprint however it is declared (FaultX Fault = "x", FaultX = Fault("x"), or in an iota-free group).
func faultValues(t *testing.T) []string {
	t.Helper()
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedTypes}, ".")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) != 0 || len(pkgs) != 1 {
		t.Fatal("the package does not load")
	}
	scope := pkgs[0].Types.Scope()
	fault := scope.Lookup("Fault")
	if fault == nil {
		t.Fatal("the package declares no Fault")
	}
	var values []string
	for _, name := range scope.Names() {
		c, ok := scope.Lookup(name).(*types.Const)
		if !ok || !types.Identical(c.Type(), fault.Type()) {
			continue
		}
		if c.Val().Kind() != constant.String {
			t.Fatalf("Fault %s is not a string", name)
		}
		values = append(values, name+"="+constant.StringVal(c.Val()))
	}
	if len(values) == 0 {
		t.Fatal("found no Fault constants")
	}
	slices.Sort(values)
	return values
}

// jsonShape describes what encoding/json makes of t: each struct field's JSON key and options, and the shape of its value.
// A slice and an array differ, and an array's shape holds its length.
func jsonShape(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Pointer:
		return "*" + jsonShape(t.Elem())
	case reflect.Slice:
		return "[]" + jsonShape(t.Elem())
	case reflect.Array:
		return fmt.Sprintf("[%d]", t.Len()) + jsonShape(t.Elem())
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

// TestJSONShapeTellsArraysFromSlices checks that the fingerprint sees metrics.Host.Load turn from a slice into a
// fixed-length array, or change its length: the zero value encodes as null or as that many zeros.
func TestJSONShapeTellsArraysFromSlices(t *testing.T) {
	load, ok := reflect.TypeOf(metrics.Host{}).FieldByName("Load")
	if !ok {
		t.Fatal("metrics.Host has no Load")
	}
	hostWithLoad := func(typ reflect.Type) string {
		return jsonShape(reflect.StructOf([]reflect.StructField{{Name: "Load", Type: typ, Tag: load.Tag}}))
	}
	seen := map[string]string{}
	for name, typ := range map[string]reflect.Type{
		"current Load":       load.Type,
		"[3]float64":         reflect.TypeOf([3]float64{}),
		"[4]float64":         reflect.TypeOf([4]float64{}),
		"[]float32":          reflect.TypeOf([]float32{}),
		"*[]float64":         reflect.TypeOf(&[]float64{}),
		"map[string]float64": reflect.TypeOf(map[string]float64{}),
	} {
		shape := hostWithLoad(typ)
		if other, dup := seen[shape]; dup {
			t.Errorf("%s and %s have the same shape %s", name, other, shape)
		}
		seen[shape] = name
	}
}
