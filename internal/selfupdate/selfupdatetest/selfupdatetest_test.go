package selfupdatetest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"slices"
	"testing"

	"kedgr/internal/releasesig"
)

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
