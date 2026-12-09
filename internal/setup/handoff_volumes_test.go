package setup

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

// Setup reads back exactly what handoff-volumes prints: one entry per requested name, in the requested order, each member
// present, and an attempt only on a held volume and only in the move attempt's grammar. Any other line is refused, and the
// refusal shows nothing of it.
func TestHeldVolumesLine(t *testing.T) {
	const attempt = "0123456789abcdef"
	names := []string{"a", "b", "c"}
	line, err := EncodeHeldVolumes([]HeldVolume{{Name: "a"}, {Name: "b", Held: true, Attempt: attempt}, {Name: "c", Held: true}})
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"volumes":[{"name":"a","held":false,"attempt":""},{"name":"b","held":true,"attempt":"0123456789abcdef"},` +
		`{"name":"c","held":true,"attempt":""}]}` + "\n"
	if string(line) != want {
		t.Fatalf("line %s, want %s", line, want)
	}
	got, err := decodeHeldVolumes(line, names)
	if err != nil || !maps.Equal(got, map[string]string{"b": attempt, "c": ""}) {
		t.Fatalf("decoded %v %v", got, err)
	}
	if got, err := decodeHeldVolumes([]byte(`{"volumes":[{"name":"a","held":false,"attempt":""}]}`), []string{"a"}); err != nil || len(got) != 0 {
		t.Fatalf("nothing held: %v %v", got, err)
	}
	entry := func(name string) string { return `{"name":"` + name + `","held":true,"attempt":""}` }
	for name, bad := range map[string]string{
		// A lost first record leaves a line that still parses (review F4).
		"one entry for two names": `{"volumes":[` + entry("b") + `]}`,
		"another order":           `{"volumes":[` + entry("b") + "," + entry("a") + "]}",
		"an extra entry":          `{"volumes":[` + entry("a") + "," + entry("b") + "," + entry("c") + "]}",
		"a missing member":        `{"volumes":[{"name":"a","held":true},` + entry("b") + "]}",
		"a null member":           `{"volumes":[{"name":"a","held":null,"attempt":""},` + entry("b") + "]}",
		"null volumes":            `{"volumes":null}`,
		"null":                    `null`,
		"an unknown member":       `{"volumes":[{"name":"a","held":true,"attempt":"","labels":{}},` + entry("b") + "]}",
		"an invalid attempt":      `{"volumes":[{"name":"a","held":true,"attempt":"SECRET x"},` + entry("b") + "]}",
		"absent with an attempt":  `{"volumes":[{"name":"a","held":false,"attempt":"` + attempt + `"},` + entry("b") + "]}",
		"two lines":               `{"volumes":[` + entry("a") + "," + entry("b") + "]}\n" + `{"volumes":[]}`,
		"empty":                   ``,
	} {
		t.Run(name, func(t *testing.T) {
			got, err := decodeHeldVolumes([]byte(bad), []string{"a", "b"})
			if !errors.Is(err, errVolumesUnread) || got != nil {
				t.Fatalf("decoded %v %v, want errVolumesUnread", got, err)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Fatalf("the refusal shows the line: %v", err)
			}
		})
	}
}
