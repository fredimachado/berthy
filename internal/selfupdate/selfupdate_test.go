package selfupdate

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"kedgr/internal/selfupdate/selfupdatetest"
)

func TestAssetName(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch string
		want         string
	}{
		{"linux", "amd64", "kedgr-linux-amd64"},
		{"linux", "arm64", "kedgr-linux-arm64"},
		{"darwin", "amd64", "kedgr-darwin-amd64"},
		{"darwin", "arm64", "kedgr-darwin-arm64"},
		{"windows", "amd64", "kedgr-windows-amd64.exe"},
	} {
		t.Run(tc.goos+"/"+tc.goarch, func(t *testing.T) {
			if got := AssetName(tc.goos, tc.goarch); got != tc.want {
				t.Fatalf("AssetName(%q, %q) = %q, want %q", tc.goos, tc.goarch, got, tc.want)
			}
		})
	}
}

func TestParseVersion(t *testing.T) {
	for _, tc := range []struct {
		in     string
		want   string
		wantOK bool
	}{
		{"v2.1.0", "v2.1.0", true},
		{"v2.2.0-rc.1", "v2.2.0-rc.1", true},
		{"2.1.0", "", false},
		{"dev", "", false},
		{"v2", "", false},
		{"v2.1.0/x", "", false},
		{"", "", false},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, ok := ParseVersion(tc.in)
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("ParseVersion(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

func TestHTTPSIsNotDowngraded(t *testing.T) {
	client := NewClient()
	if client.Timeout != 0 {
		t.Fatalf("Timeout = %v, want 0", client.Timeout)
	}
	tr, ok := client.Transport.(*http.Transport)
	if !ok || tr.ResponseHeaderTimeout != 30*time.Second {
		t.Fatalf("Transport = %T (ResponseHeaderTimeout=%v), want *http.Transport with 30s", client.Transport, tr.ResponseHeaderTimeout)
	}
	if client.CheckRedirect == nil {
		t.Fatal("CheckRedirect is nil")
	}

	req := func(raw string) *http.Request {
		t.Helper()
		r, err := http.NewRequest(http.MethodGet, raw, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	httpsReq := req("https://example.com/a")
	httpsNext := req("https://cdn.example.com/b")
	httpNext := req("http://cdn.example.com/b")

	if err := client.CheckRedirect(httpNext, []*http.Request{httpsReq}); err == nil {
		t.Fatal("CheckRedirect allowed https -> http downgrade")
	}
	if err := client.CheckRedirect(httpsNext, []*http.Request{httpsReq}); err != nil {
		t.Fatalf("CheckRedirect refused https -> https: %v", err)
	}
	via := make([]*http.Request, 11)
	for i := range via {
		via[i] = httpsReq
	}
	if err := client.CheckRedirect(httpsNext, via); err == nil {
		t.Fatal("CheckRedirect allowed more than 10 hops")
	}
}

func TestLatestRedirect(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		location string
		want     string
		wantR13  bool
	}{
		{"valid 302", http.StatusFound, "/owner/repo/releases/tag/v2.1.0", "v2.1.0", false},
		{"200 response", http.StatusOK, "", "", true},
		{"prerelease tag", http.StatusFound, "/owner/repo/releases/tag/v2.1.0-rc.1", "", true},
		{"latest tag", http.StatusFound, "/owner/repo/releases/tag/latest", "", true},
		{"traversal tag", http.StatusFound, "/owner/repo/releases/tag/../v1", "", true},
		{"empty location", http.StatusFound, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				requests = append(requests, r.URL.Path)
				mu.Unlock()
				if r.URL.Path == "/latest" {
					if tc.location != "" {
						w.Header().Set("Location", tc.location)
					}
					w.WriteHeader(tc.status)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatal(err)
			}

			got, err := latest(context.Background(), srv.Client(), srv.URL+"/latest")
			mu.Lock()
			gotReqs := slices.Clone(requests)
			mu.Unlock()

			if !slices.Equal(gotReqs, []string{"/latest"}) {
				t.Fatalf("requests = %v, want [/latest] (redirect must not be followed)", gotReqs)
			}
			if tc.wantR13 {
				var refusal *Refusal
				wantText := "could not read the latest release from " + u.Host
				if !errors.As(err, &refusal) || refusal.Text != wantText || got != "" {
					t.Fatalf("latest = (%q, %v), want refusal %q", got, err, wantText)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("latest = (%q, %v), want (%q, nil)", got, err, tc.want)
			}
		})
	}

	t.Run("selfupdatetest site", func(t *testing.T) {
		site := selfupdatetest.NewSite(t)
		site.Latest = "v2.1.0"
		got, err := latest(context.Background(), site.Server.Client(), site.Server.URL+"/latest")
		if err != nil || got != "v2.1.0" {
			t.Fatalf("latest = (%q, %v), want (\"v2.1.0\", nil)", got, err)
		}
		if gotReqs := site.Requests(); !slices.Equal(gotReqs, []string{"/latest"}) {
			t.Fatalf("Requests() = %v, want [/latest]", gotReqs)
		}
	})
}
