package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// fakeVolumes is the server's Docker as handoff-volumes reads it: the labels of each volume it holds, and a name whose
// read fails. It has no method but the one GET the helper may use.
type fakeVolumes struct {
	held   map[string]map[string]string
	broken string
	asked  []string
}

func (f *fakeVolumes) VolumeLabels(_ context.Context, name string) (map[string]string, bool, error) {
	f.asked = append(f.asked, name)
	if name == f.broken {
		return nil, false, errors.New("Error response from daemon: SECRET")
	}
	labels, ok := f.held[name]
	return labels, ok, nil
}

// handoff-volumes answers one line with one entry per name, in order: whether Docker holds it, and its move label only
// when that label is a move attempt. Nothing else of a volume leaves the server (plan-471 I1 to I3).
func TestPrintHeldVolumes(t *testing.T) {
	docker := &fakeVolumes{held: map[string]map[string]string{
		"b": {"kedgr.handoff-attempt": "0123456789abcdef", "other": "SECRET-other"},
		"c": {"kedgr.handoff-attempt": "SECRET-x y"},
		"d": nil,
	}}
	var out, errout bytes.Buffer
	if code := printHeldVolumes(context.Background(), docker, []string{"a", "b", "c", "d"}, &out, &errout); code != 0 || errout.Len() != 0 {
		t.Fatalf("exit %d, stderr %q", code, errout.String())
	}
	if !slices.Equal(docker.asked, []string{"a", "b", "c", "d"}) {
		t.Fatalf("asked %q", docker.asked)
	}
	if strings.Count(out.String(), "\n") != 1 || !strings.HasSuffix(out.String(), "\n") || strings.Contains(out.String(), "SECRET") {
		t.Fatalf("answer %q", out.String())
	}
	var line struct {
		Volumes []struct {
			Name    string `json:"name"`
			Held    bool   `json:"held"`
			Attempt string `json:"attempt"`
		} `json:"volumes"`
	}
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	want := []string{"a false ", "b true 0123456789abcdef", "c true ", "d true "}
	var got []string
	for _, v := range line.Volumes {
		got = append(got, v.Name+" "+map[bool]string{false: "false", true: "true"}[v.Held]+" "+v.Attempt)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("entries %q, want %q", got, want)
	}
}

// A read that fails leaves the answer empty: an answer for some names only would read as a complete one (plan-471 A5).
func TestPrintHeldVolumesWritesNothingOnAnError(t *testing.T) {
	docker := &fakeVolumes{held: map[string]map[string]string{"a": nil}, broken: "b"}
	var out, errout bytes.Buffer
	if code := printHeldVolumes(context.Background(), docker, []string{"a", "b", "c"}, &out, &errout); code != 1 || out.Len() != 0 ||
		errout.String() != "handoff-volumes: could not read the volumes\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errout.String())
	}
}

// handoff-volumes refuses a usage mistake with exit 2 and its usage line, before it looks at the server and without an
// agent configuration.
func TestHandoffVolumesUsage(t *testing.T) {
	const usage = "handoff-volumes: expected an absolute clean socket path and one or more volume names\n"
	for _, args := range [][]string{
		nil,
		{"/var/run/docker.sock"},
		{"docker.sock", "a"},
		{"/var/run/../run/docker.sock", "a"},
		{"/var/run/docker.sock", "-rf"},
		{"/var/run/docker.sock", "a b"},
		{"/var/run/docker.sock", "a", "b", "a"},
	} {
		var out, errout bytes.Buffer
		if code := Run(append([]string{"agent", "handoff-volumes"}, args...), &out, &errout); code != 2 || out.Len() != 0 || errout.String() != usage {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out.String(), errout.String())
		}
	}
	// Valid arguments: off the server the helper refuses to run; on Linux, a socket nobody listens on is a read failure.
	socket := filepath.ToSlash(filepath.Join(t.TempDir(), "docker.sock"))
	if runtime.GOOS != "linux" {
		socket = "/run/kedgr-test-absent.sock"
	}
	var out, errout bytes.Buffer
	code := Run([]string{"agent", "handoff-volumes", socket, "a", "b"}, &out, &errout)
	want := "handoff-volumes: could not read the volumes\n"
	if runtime.GOOS != "linux" {
		want = "handoff-volumes runs on the server\n"
	}
	if code != 1 || out.Len() != 0 || errout.String() != want {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), errout.String())
	}
}
