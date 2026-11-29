package deploy

import (
	"reflect"
	"testing"

	"berthy/internal/api"
)

func TestDeployRequestWrapperExportsOnlyWireRequest(t *testing.T) {
	var exported []reflect.StructField
	typ := reflect.TypeOf(Request{})
	for i := range typ.NumField() {
		field := typ.Field(i)
		if field.IsExported() {
			exported = append(exported, field)
		}
	}
	if len(exported) != 1 {
		t.Fatalf("Request has %d exported direct fields, want one", len(exported))
	}
	field := exported[0]
	if !field.Anonymous || field.Type != reflect.TypeOf(api.DeployRequest{}) {
		t.Fatalf("Request's exported field is %+v, want embedded api.DeployRequest", field)
	}
}
