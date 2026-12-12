package manifest

import (
	"strings"
	"testing"
)

func TestServiceNameErrorNamesANameOver63Characters(t *testing.T) {
	m := Manifest{Project: "shop"}
	app := strings.Repeat("a", 63-len("shop-prod--web"))
	if got := m.ServiceNameError("prod", app, "web"); got != "" {
		t.Fatalf("63 characters: %q", got)
	}
	app += "a"
	name := m.ServiceName("prod", app, "web")
	want := "name " + name + " is longer than 63 characters; shorten the project, environment, app or role"
	if got := m.ServiceNameError("prod", app, "web"); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}
