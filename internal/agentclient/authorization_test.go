package agentclient

import (
	"errors"
	"testing"
)

func TestParseAuthorizationReadsEachDecision(t *testing.T) {
	for _, tc := range []struct {
		body string
		want Authorization
	}{
		{`{"decision":"allowed","reason":"","caller":{"scope":"deploy","agent":false}}`, Authorization{Decision: "allowed", Reason: "", Caller: Identity{Scope: "deploy"}}},
		{`{"decision":"requires_approval","reason":"protected","caller":{"scope":"deploy","agent":true}}`, Authorization{Decision: "requires_approval", Reason: "protected", Caller: Identity{Scope: "deploy", Agent: true}}},
		{`{"decision":"denied","reason":"token","caller":{"scope":"read","agent":false}}`, Authorization{Decision: "denied", Reason: "token", Caller: Identity{Scope: "read"}}},
		{`{"decision":"denied","reason":"admin_option","caller":{"scope":"admin","agent":true}}`, Authorization{Decision: "denied", Reason: "admin_option", Caller: Identity{Scope: "admin", Agent: true}}},
		{`{"decision":"allowed","reason":"","caller":{"scope":"admin","agent":false,"later":1},"later":1}`, Authorization{Decision: "allowed", Caller: Identity{Scope: "admin"}}},
	} {
		t.Run(tc.body, func(t *testing.T) {
			got, err := ParseAuthorization([]byte(tc.body))
			if err != nil || got != tc.want {
				t.Errorf("ParseAuthorization = %+v, %v, want %+v, nil", got, err, tc.want)
			}
		})
	}
}

func TestParseAuthorizationRefusesAnAnswerWithoutAValidDecision(t *testing.T) {
	const caller = `"caller":{"scope":"deploy","agent":false}`
	for _, tc := range []struct {
		name, body string
	}{
		{"decision missing", `{"reason":"",` + caller + `}`},
		{"unknown decision", `{"decision":"maybe","reason":"",` + caller + `}`},
		{"allowed with a reason", `{"decision":"allowed","reason":"protected",` + caller + `}`},
		{"denied without a reason", `{"decision":"denied","reason":"",` + caller + `}`},
		{"reason missing", `{"decision":"allowed",` + caller + `}`},
		{"reason null", `{"decision":"allowed","reason":null,` + caller + `}`},
		{"reason a number", `{"decision":"allowed","reason":0,` + caller + `}`},
		{"decision null", `{"decision":null,"reason":"",` + caller + `}`},
		{"caller missing", `{"decision":"allowed","reason":""}`},
		{"caller agent a string", `{"decision":"allowed","reason":"","caller":{"scope":"deploy","agent":"true"}}`},
		{"caller scope owner", `{"decision":"allowed","reason":"","caller":{"scope":"owner","agent":false}}`},
		{"caller null", `{"decision":"allowed","reason":"","caller":null}`},
		{"decision repeated", `{"decision":"denied","decision":"allowed","reason":"",` + caller + `}`},
		{"decision case alias", `{"decision":"allowed","Decision":"denied","reason":"",` + caller + `}`},
		{"trailing object", `{"decision":"allowed","reason":"",` + caller + `}{}`},
		{"invalid UTF-8", `{"decision":"allowed","reason":"",` + caller + `,"x":"` + "\xff" + `"}`},
		{"array", `[]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseAuthorization([]byte(tc.body))
			if !errors.Is(err, ErrInvalidResponse) {
				t.Errorf("ParseAuthorization = %+v, %v, want ErrInvalidResponse", got, err)
			}
		})
	}
}
