package setup

import (
	"testing"
)

func TestDecodeAppliedPlacementsStrictKeys(t *testing.T) {
	bad := []struct {
		name string
		raw  string
	}{
		{"conflicting Pinned alias", `{"apps":[{"app":"db","has_data":true,"pinned":false,"Pinned":true}]}`},
		{"conflicting Has_Data alias", `{"apps":[{"app":"db","has_data":true,"Has_Data":false,"pinned":false}]}`},
		{"conflicting App alias", `{"apps":[{"app":"db","App":"web","has_data":true,"pinned":true}]}`},
		{"uppercase Apps", `{"Apps":[{"app":"db","has_data":true,"pinned":true}]}`},
		{"duplicate pinned", `{"apps":[{"app":"db","has_data":true,"pinned":false,"pinned":true}]}`},
		{"unknown top-level field", `{"apps":[{"app":"db","has_data":true,"pinned":true}],"extra":1}`},
		{"unknown app field", `{"apps":[{"app":"db","has_data":true,"pinned":true,"extra":1}]}`},
		{"unknown role field", `{"apps":[{"app":"db","has_data":true,"pinned":true,"roles":[{"role":"web","Extra":true}]}]}`},
		{"unknown retained field", `{"apps":[{"app":"db","has_data":true,"pinned":true}],"retained":[{"app":"db","server":"pg","kind":"volume","Server":"api1"}]}`},
		{"empty object", `{}`},
		{"null apps", `{"apps":null}`},
		{"missing pinned", `{"apps":[{"app":"db","has_data":true}]}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := decodeAppliedPlacements([]byte(tc.raw)); err == nil {
				t.Fatalf("decodeAppliedPlacements(%s) succeeded with %+v, want error", tc.raw, got)
			}
		})
	}

	t.Run("valid reply decodes", func(t *testing.T) {
		raw := `{"apps":[{"app":"db","kind":"compose","has_data":true,"pinned":true,"servers":["pg"],"data_servers":["pg"],"roles":[{"role":"db","has_data":true,"server":"pg"}]}],"retained":[{"app":"cache","server":"api1","kind":"volume"}]}`
		got, err := decodeAppliedPlacements([]byte(raw))
		if err != nil {
			t.Fatalf("valid reply failed: %v", err)
		}
		if len(got.Apps) != 1 || got.Apps[0].App != "db" || !got.Apps[0].HasData || !got.Apps[0].Pinned || len(got.Retained) != 1 {
			t.Fatalf("unexpected reply: %+v", got)
		}
	})
}
