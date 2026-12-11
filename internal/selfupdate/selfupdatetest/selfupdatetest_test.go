package selfupdatetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"testing"

	"kedgr/internal/releasesig"
)

func init() { HelperMain() }

func TestSitePublishVerifiesWithDigest(t *testing.T) {
	site := NewSite(t)
	binary := []byte("fake kedgr release binary")
	site.Publish("v2.1.0", "kedgr-linux-amd64", binary)

	fetch := func(path string) []byte {
		t.Helper()
		resp, err := site.Server.Client().Get(site.Server.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return body
	}

	sums := fetch("/dl/v2.1.0/checksums.txt")
	sig := fetch("/dl/v2.1.0/checksums.txt.sig")
	gotBin := fetch("/dl/v2.1.0/kedgr-linux-amd64")

	gotDigest, err := releasesig.Digest(Keys(), "v2.1.0", sums, sig, "kedgr-linux-amd64")
	if err != nil {
		t.Fatalf("releasesig.Digest = %v", err)
	}
	wantSum := sha256.Sum256(binary)
	wantDigest := hex.EncodeToString(wantSum[:])
	if gotDigest != wantDigest {
		t.Fatalf("digest = %q, want %q", gotDigest, wantDigest)
	}
	if !bytes.Equal(gotBin, binary) {
		t.Fatalf("downloaded binary = %q, want %q", gotBin, binary)
	}
	wantReqs := []string{"/dl/v2.1.0/checksums.txt", "/dl/v2.1.0/checksums.txt.sig", "/dl/v2.1.0/kedgr-linux-amd64"}
	if gotReqs := site.Requests(); !slices.Equal(gotReqs, wantReqs) {
		t.Fatalf("Requests() = %v, want %v", gotReqs, wantReqs)
	}
}

func TestHelperMainExitCode(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "version", "--json")
	cmd.Env = append(os.Environ(), "KEDGR_SELFUPDATE_HELPER=v2.1.0", "KEDGR_SELFUPDATE_HELPER_EXIT=3")
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 3 {
		t.Fatalf("cmd.Output err = %v, want exit code 3", err)
	}
	var report struct {
		Version string `json:"version"`
		Release bool   `json:"release"`
	}
	if err := json.Unmarshal(out, &report); err != nil || report.Version != "v2.1.0" || !report.Release {
		t.Fatalf("stdout = %q (%+v, %v), want valid v2.1.0 release report", out, report, err)
	}
}
