package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"berthy/internal/keycopy"
	"berthy/internal/scope"
)

func TestDoctorJSONRejectsRepeatedKeyID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"key_id":"0123456789abcdef","key_id":"fedcba9876543210"}`)
	}))
	defer server.Close()
	var out, errs bytes.Buffer
	code := Run([]string{"doctor", "-e", "dev", "--config", ingressCLIConfig(t, server.URL), "--json"}, &out, &errs)
	if code != 1 || errs.String() != "invalid agent response\n" || out.Len() != 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errs.String())
	}
}

func TestDoctorDoesNotTreatKEYIDAsKeyID(t *testing.T) {
	home := t.TempDir()
	oldHome := KeyHome
	KeyHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { KeyHome = oldHome })
	dir := filepath.Join(home, ".berthy", "keys")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	id := scope.ID{Project: "demo", Environment: "dev"}
	if err := os.WriteFile(filepath.Join(dir, keycopy.FileName(id, "0123456789abcdef")), []byte("marker"), 0600); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"checks":[],"KEY_ID":"fedcba9876543210"}`)
	}))
	defer server.Close()
	var out, errs bytes.Buffer
	code := Run([]string{"doctor", "-e", "dev", "--config", ingressCLIConfig(t, server.URL), "--json"}, &out, &errs)
	if code != 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errs.String())
	}
	if strings.Contains(out.String(), "warning:") || strings.Contains(errs.String(), "warning:") {
		t.Fatalf("KEY_ID triggered key-copy warning: stdout %q stderr %q", out.String(), errs.String())
	}
	if strings.Contains(errs.String(), "invalid agent response") {
		t.Fatalf("refused unknown KEY_ID member: stderr %q", errs.String())
	}
}

func TestDoctorIgnoresBooleanKEYID(t *testing.T) {
	home := t.TempDir()
	oldHome := KeyHome
	KeyHome = func() (string, error) { return home, nil }
	t.Cleanup(func() { KeyHome = oldHome })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"checks":[],"KEY_ID":false}`)
	}))
	defer server.Close()
	var out, errs bytes.Buffer
	code := Run([]string{"doctor", "-e", "dev", "--config", ingressCLIConfig(t, server.URL), "--json"}, &out, &errs)
	if code != 0 || errs.String() != "" || out.Len() == 0 {
		t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errs.String())
	}
	if strings.Contains(out.String(), "warning:") || strings.Contains(errs.String(), "warning:") {
		t.Fatalf("KEY_ID triggered key-copy warning: stdout %q stderr %q", out.String(), errs.String())
	}
}

func TestDoctorRejectsNullKeyID(t *testing.T) {
	for _, asJSON := range []bool{false, true} {
		name := "human"
		if asJSON {
			name = "json"
		}
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"checks":[],"key_id":null}`)
			}))
			defer server.Close()
			args := []string{"doctor", "-e", "dev", "--config", ingressCLIConfig(t, server.URL)}
			if asJSON {
				args = append(args, "--json")
			}
			var out, errs bytes.Buffer
			code := Run(args, &out, &errs)
			if code != 1 || errs.String() != "invalid agent response\n" || out.Len() != 0 {
				t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errs.String())
			}
		})
	}
}
