// Package selfupdatetest provides a fake release site and helper-mode binary entry point for self-update tests.
package selfupdatetest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"kedgr/internal/releasesig"
)

// testSeed signs the releases served by Site. It exists only for tests.
var testSeed = bytes.Repeat([]byte{7}, ed25519.SeedSize)

// Keys returns the public key of the seed Publish signs with.
func Keys() []ed25519.PublicKey {
	return []ed25519.PublicKey{ed25519.NewKeyFromSeed(testSeed).Public().(ed25519.PublicKey)}
}

// HelperMain turns a test binary into a fake kedgr when KEDGR_SELFUPDATE_HELPER is set: for the arguments
// "version --json" it prints {"version": <the variable>, "release": <KEDGR_SELFUPDATE_HELPER_RELEASE != "false">} and
// exits with KEDGR_SELFUPDATE_HELPER_EXIT (0 when unset); with the value "fail" it exits 3; with the value "wait" it
// prints "ready\n" and then blocks until its standard input closes, so a test can hold a binary running. Otherwise it
// returns. A test file calls it from an init function.
func HelperMain() {
	mode := os.Getenv("KEDGR_SELFUPDATE_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "wait":
		fmt.Fprintln(os.Stdout, "ready")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	case "fail":
		os.Exit(3)
	}
	if len(os.Args) == 3 && os.Args[1] == "version" && os.Args[2] == "--json" {
		out := struct {
			Version string `json:"version"`
			Release bool   `json:"release"`
		}{
			Version: mode,
			Release: os.Getenv("KEDGR_SELFUPDATE_HELPER_RELEASE") != "false",
		}
		if err := json.NewEncoder(os.Stdout).Encode(out); err != nil {
			os.Exit(2)
		}
		code := 0
		if raw := os.Getenv("KEDGR_SELFUPDATE_HELPER_EXIT"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil {
				os.Exit(2)
			}
			code = n
		}
		os.Exit(code)
	}
}

// Site is a fake release site: GET /latest redirects to /releases/tag/<Latest>; GET /dl/<version>/<file> serves Files.
type Site struct {
	Server *httptest.Server
	Latest string                       // the tag /latest redirects to; "" answers 200
	Files  map[string]map[string][]byte // version -> file name -> content; a missing file answers 404

	mu       sync.Mutex
	requests []string
}

// NewSite starts a Site backed by an httptest.Server that is closed when t finishes.
func NewSite(t testing.TB) *Site {
	t.Helper()
	s := &Site{
		Files: make(map[string]map[string][]byte),
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Server.Close)
	return s
}

// Requests returns the paths requested from the site, in order.
func (s *Site) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

// Publish signs and adds release version with one asset: its checksums.txt, checksums.txt.sig and the asset itself.
func (s *Site) Publish(version, asset string, binary []byte) {
	sum := sha256.Sum256(binary)
	sums := []byte(hex.EncodeToString(sum[:]) + "  " + asset + "\n")
	sig := releasesig.Sign(testSeed, version, sums)

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Files == nil {
		s.Files = make(map[string]map[string][]byte)
	}
	s.Files[version] = map[string][]byte{
		"checksums.txt":     sums,
		"checksums.txt.sig": sig,
		asset:               bytes.Clone(binary),
	}
}

func (s *Site) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.URL.Path)
	if r.Method != http.MethodGet {
		s.mu.Unlock()
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.URL.Path == "/latest" {
		latest := s.Latest
		s.mu.Unlock()
		if latest == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Location", "/releases/tag/"+latest)
		w.WriteHeader(http.StatusFound)
		return
	}
	if rest, ok := strings.CutPrefix(r.URL.Path, "/dl/"); ok {
		ver, file, cutOK := strings.Cut(rest, "/")
		if cutOK && ver != "" && file != "" && !strings.Contains(file, "/") {
			if body, exists := s.Files[ver][file]; exists {
				data := bytes.Clone(body)
				s.mu.Unlock()
				w.WriteHeader(http.StatusOK)
				if _, err := w.Write(data); err != nil {
					return
				}
				return
			}
		}
	}
	s.mu.Unlock()
	http.NotFound(w, r)
}
