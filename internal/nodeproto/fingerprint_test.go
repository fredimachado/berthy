package nodeproto_test

import (
	"crypto/sha256"
	"encoding"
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

// fingerprints pins what each protocol means: its Routes, Fault values and the JSON its answers encode to. Once a release
// ships the fingerprint of a protocol, a change to any of them needs Protocol+1 and a new entry here; until then the commit
// that changes them updates the entry.
var fingerprints = map[int]string{
	1: "108d15070cfb62e985dd2a542b2ebb989b6ca5760450ac4c3c9e160788667520",
}

// fingerprintRoutes holds the Routes of each earlier protocol. The agent accepts a node one protocol behind, so Routes stays
// a superset of fingerprintRoutes[Protocol-1]. Protocol 0 had no routes; 4d adds the Routes of protocol 1 here.
var fingerprintRoutes = map[int][]nodeproto.Route{
	0: nil,
}

// wireSample is one type the node and the agent exchange as JSON: its zero value, and a full value in which every field,
// element and pointed-to value is non-zero.
type wireSample struct{ zero, full any }

// wireSamples are the node's JSON answers. 4d adds ComposeRequest.
func wireSamples() []wireSample {
	f := func(v float64) *float64 { return &v }
	u := func(v uint64) *uint64 { return &v }
	return []wireSample{
		{nodeproto.Hello{}, nodeproto.Hello{Protocol: 1, NodeID: "node-1"}},
		{nodeproto.ErrorBody{}, nodeproto.ErrorBody{Fault: nodeproto.FaultRoute}},
		{metrics.Host{}, metrics.Host{
			CPUPercent: f(12.5), MemoryTotal: u(1), MemoryAvailable: u(2), SwapTotal: u(3), SwapFree: u(4),
			Load: []float64{0.25, 0.5, 0.75}, CPUTempCelsius: f(41.5), CPUCount: u(5), UptimeSeconds: u(6),
			DiskReadBytes: u(7), DiskWriteBytes: u(8), NetworkRXBytes: u(9), NetworkTXBytes: u(10),
			Mounts: []metrics.Mount{{Path: "/", Total: 11, Available: 12, InodesTotal: 13, InodesFree: 14}},
			Errors: []string{"swap: unreadable"},
		}},
	}
}

// specialEncodings lists, on purpose, each type inside a wire type that encoding/json does not encode by its fields and
// kind alone: one with a MarshalJSON or MarshalText method, an encoding/json type such as json.Number, or an interface.
// Its sample must then show every form its encoding takes. It is empty: no wire type holds one.
var specialEncodings = map[reflect.Type]bool{}

func TestProtocolFingerprint(t *testing.T) {
	want, ok := fingerprints[nodeproto.Protocol]
	if !ok {
		t.Fatalf("no pinned fingerprint for protocol %d", nodeproto.Protocol)
	}
	if got := protocolFingerprint(t); got != want {
		t.Errorf("protocol %d fingerprint = %s, pinned %s: a change to Routes, Fault or an answer's JSON needs a new protocol once the pinned one has shipped", nodeproto.Protocol, got, want)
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

// protocolFingerprint is the SHA-256 of Routes, every Fault constant the package declares, and each wire type's part
// (wirePart): its type's static description and what encoding/json makes of its zero and full samples. It fails the
// test when a wire type holds an encoding the samples cannot be trusted to show (an embedded field, a marshaler, an
// encoding/json type, an interface, a custom IsZero under omitzero), or when a full sample leaves a field zero, so a
// new field cannot go unseen.
func protocolFingerprint(t *testing.T) string {
	t.Helper()
	routes, err := json.Marshal(nodeproto.Routes)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "routes %s\nfaults %s\n", routes, strings.Join(faultValues(t), ","))
	for _, s := range wireSamples() {
		typ := reflect.TypeOf(s.zero)
		if reflect.TypeOf(s.full) != typ {
			t.Errorf("the full sample of %v is a %T", typ, s.full)
		}
		for _, problem := range specialEncoding(typ, typ.String(), map[reflect.Type]bool{}) {
			t.Error(problem)
		}
		for _, problem := range zeroParts(reflect.ValueOf(s.full), typ.String()) {
			t.Errorf("the full sample leaves %s zero", problem)
		}
		b.WriteString(wirePart(t, s))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// wirePart is a wire type's part of the fingerprint: the static description of its type, which holds every json tag
// option whether or not a sample shows it, and what encoding/json makes of its samples.
func wirePart(t *testing.T, s wireSample) string {
	t.Helper()
	return "type " + typeDescriptor(reflect.TypeOf(s.zero), map[reflect.Type]bool{}) + "\n" + wireText(t, s)
}

// typeDescriptor describes t through structs, pointers, slices, arrays and map keys and values: each named type by
// package path, name and kind, each array with its length, and each struct field that encoding/json can see (exported
// or embedded) by its Go name, its type and its raw json tag. A named struct is described in full once and by name after.
func typeDescriptor(t reflect.Type, seen map[reflect.Type]bool) string {
	name := t.Kind().String()
	if t.Name() != "" {
		name = t.PkgPath() + "." + t.Name() + " " + name
	}
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice:
		return name + "(" + typeDescriptor(t.Elem(), seen) + ")"
	case reflect.Array:
		return fmt.Sprintf("%s[%d](%s)", name, t.Len(), typeDescriptor(t.Elem(), seen))
	case reflect.Map:
		return name + "(" + typeDescriptor(t.Key(), seen) + ": " + typeDescriptor(t.Elem(), seen) + ")"
	case reflect.Struct:
		if seen[t] {
			return name
		}
		seen[t] = true
		var b strings.Builder
		b.WriteString(name + "{")
		for i := range t.NumField() {
			f := t.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			tag, ok := f.Tag.Lookup("json")
			fmt.Fprintf(&b, "%s %s json:%t%q; ", f.Name, typeDescriptor(f.Type, seen), ok, tag)
		}
		return b.String() + "}"
	}
	return name
}

// oddZero reports 0 and 1 as zero, so encoding/json omits an omitzero field that holds 1 as it omits one that holds 0.
type oddZero int

func (z oddZero) IsZero() bool { return z == 0 || z == 1 }

// oddZeroPointer is oddZero with IsZero on the pointer.
type oddZeroPointer int

func (z *oddZeroPointer) IsZero() bool { return *z == 0 || *z == 1 }

// TestWirePartSeesTagOptions checks, on test-only copies of metrics.Host, that a change of a json tag option changes a
// wire type's part of the fingerprint even when it leaves both samples' encodings unchanged.
func TestWirePartSeesTagOptions(t *testing.T) {
	mountAvailable := func() wireSample {
		type mount struct {
			Available uint64 `json:"available"`
		}
		type host struct {
			Mounts []mount `json:"mounts"`
		}
		return wireSample{host{}, host{Mounts: []mount{{Available: 12}}}}
	}
	mountAvailableOmitempty := func() wireSample {
		type mount struct {
			Available uint64 `json:"available,omitempty"`
		}
		type host struct {
			Mounts []mount `json:"mounts"`
		}
		return wireSample{host{}, host{Mounts: []mount{{Available: 12}}}}
	}
	errorsOmitempty := func() wireSample {
		type host struct {
			Errors []string `json:"errors,omitempty"`
		}
		return wireSample{host{}, host{Errors: []string{"swap: unreadable"}}}
	}
	errorsOmitzero := func() wireSample {
		type host struct {
			Errors []string `json:"errors,omitzero"`
		}
		return wireSample{host{}, host{Errors: []string{"swap: unreadable"}}}
	}
	for _, c := range []struct {
		name string
		a, b wireSample
	}{
		{"Mount.Available gaining omitempty", mountAvailable(), mountAvailableOmitempty()},
		{"Host.Errors from omitempty to omitzero", errorsOmitempty(), errorsOmitzero()},
	} {
		if wireText(t, c.a) != wireText(t, c.b) {
			t.Fatalf("%s: the samples differ, so they do not show the case", c.name)
		}
		if wirePart(t, c.a) == wirePart(t, c.b) {
			t.Errorf("%s leaves the wire part unchanged", c.name)
		}
	}
}

// TestSpecialEncodingRefusesCustomIsZero checks that an omitzero field whose type decides its own zero is refused: the
// samples cannot show which values it omits.
func TestSpecialEncodingRefusesCustomIsZero(t *testing.T) {
	type value struct {
		Extra oddZero `json:"extra,omitzero"`
	}
	type pointer struct {
		Extra oddZeroPointer `json:"extra,omitzero"`
	}
	type withoutOmitzero struct {
		Extra oddZero `json:"extra"`
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[value](), reflect.TypeFor[pointer]()} {
		if problems := specialEncoding(typ, typ.String(), map[reflect.Type]bool{}); len(problems) == 0 {
			t.Errorf("%v: an omitzero field with its own IsZero is not refused", typ)
		}
	}
	typ := reflect.TypeFor[withoutOmitzero]()
	if problems := specialEncoding(typ, typ.String(), map[reflect.Type]bool{}); len(problems) != 0 {
		t.Errorf("%v without omitzero refused: %v", typ, problems)
	}
}

// wireText is what encoding/json makes of a sample's zero and full values.
func wireText(t *testing.T, s wireSample) string {
	t.Helper()
	zero, err := json.Marshal(s.zero)
	if err != nil {
		t.Fatalf("%T zero: %v", s.zero, err)
	}
	full, err := json.Marshal(s.full)
	if err != nil {
		t.Fatalf("%T full: %v", s.full, err)
	}
	return fmt.Sprintf("%T zero %s\n%T full %s\n", s.zero, zero, s.full, full)
}

var (
	jsonMarshaler = reflect.TypeFor[json.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	zeroReporter  = reflect.TypeFor[interface{ IsZero() bool }]()
)

// ownIsZero reports whether t, or a pointer to t, has an IsZero() bool method, which omitzero then calls.
func ownIsZero(t reflect.Type) bool {
	return t.Implements(zeroReporter) || reflect.PointerTo(t).Implements(zeroReporter)
}

// omitsZero reports whether f's json tag has the omitzero option.
func omitsZero(f reflect.StructField) bool {
	_, options, _ := strings.Cut(f.Tag.Get("json"), ",")
	return slices.Contains(strings.Split(options, ","), "omitzero")
}

// specialEncoding lists each place in t, reached by path, whose JSON does not follow from its fields and kind alone: an
// embedded field (encoding/json promotes its fields), a type or pointer to it with MarshalJSON or MarshalText, a type from
// encoding/json (json.Number encodes a string as a number), an interface, or an omitzero field whose type (or pointer
// to it) has its own IsZero, which decides which values the samples cannot show. Types in specialEncodings are allowed.
func specialEncoding(t reflect.Type, path string, seen map[reflect.Type]bool) []string {
	if seen[t] || specialEncodings[t] {
		return nil
	}
	seen[t] = true
	pt := reflect.PointerTo(t)
	switch {
	case t.Implements(jsonMarshaler) || pt.Implements(jsonMarshaler) || t.Implements(textMarshaler) || pt.Implements(textMarshaler):
		return []string{fmt.Sprintf("%s: %v has its own JSON or text encoding", path, t)}
	case t.PkgPath() == "encoding/json":
		return []string{fmt.Sprintf("%s: %v is an encoding/json type", path, t)}
	}
	switch t.Kind() {
	case reflect.Interface:
		return []string{fmt.Sprintf("%s: %v is an interface", path, t)}
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return specialEncoding(t.Elem(), path+"[]", seen)
	case reflect.Map:
		return append(specialEncoding(t.Key(), path+"{key}", seen), specialEncoding(t.Elem(), path+"{}", seen)...)
	case reflect.Struct:
		var problems []string
		for i := range t.NumField() {
			f := t.Field(i)
			switch {
			case f.Anonymous:
				problems = append(problems, fmt.Sprintf("%s.%s: an embedded field", path, f.Name))
			case f.IsExported() && omitsZero(f) && ownIsZero(f.Type):
				problems = append(problems, fmt.Sprintf("%s.%s: omitzero with %v's own IsZero", path, f.Name, f.Type))
			case f.IsExported():
				problems = append(problems, specialEncoding(f.Type, path+"."+f.Name, seen)...)
			}
		}
		return problems
	}
	return nil
}

// zeroParts lists each part of v, by path, that is zero: a field, a pointed-to value, or an element. An empty slice or
// map counts as zero.
func zeroParts(v reflect.Value, path string) []string {
	if v.IsZero() || (v.Kind() == reflect.Slice || v.Kind() == reflect.Map) && v.Len() == 0 {
		return []string{path}
	}
	var zero []string
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		zero = zeroParts(v.Elem(), path)
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			zero = append(zero, zeroParts(v.Index(i), fmt.Sprintf("%s[%d]", path, i))...)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			zero = append(zero, zeroParts(v.MapIndex(k), fmt.Sprintf("%s[%v]", path, k))...)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				zero = append(zero, zeroParts(v.Field(i), path+"."+v.Type().Field(i).Name)...)
			}
		}
	}
	return zero
}

// TestWireTextSeesLoadAsAnArray checks, on test-only copies of metrics.Host's Load, that turning the slice into a
// fixed-length array changes the wire text: the zero value encodes as null or as three zeros.
func TestWireTextSeesLoadAsAnArray(t *testing.T) {
	type hostLoadSlice struct {
		Load []float64 `json:"load"`
	}
	type hostLoadArray struct {
		Load [3]float64 `json:"load"`
	}
	slice := wireText(t, wireSample{hostLoadSlice{}, hostLoadSlice{Load: []float64{0.25, 0.5, 0.75}}})
	array := wireText(t, wireSample{hostLoadArray{}, hostLoadArray{Load: [3]float64{0.25, 0.5, 0.75}}})
	slice, array = strings.ReplaceAll(slice, "hostLoadSlice", "host"), strings.ReplaceAll(array, "hostLoadArray", "host")
	if slice == array {
		t.Fatalf("a slice and an array Load have the same wire text:\n%s", slice)
	}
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
