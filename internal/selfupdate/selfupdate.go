// Package selfupdate resolves, verifies, downloads, self-tests, and swaps a Kedgr CLI binary.
package selfupdate

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"kedgr/internal/version"
)

// Config is everything an update needs from outside. The command fills it; tests fill it with fakes.
type Config struct {
	Current      string              // this CLI's version, a release version ("v2.1.0")
	OS, Arch     string              // runtime.GOOS, runtime.GOARCH
	Executable   string              // os.Executable() of the running CLI
	Base         string              // release download base: <Base>/<version>/<file>
	LatestURL    string              // answers with a redirect to .../releases/tag/<version>; "" when Base is a mirror
	Keys         []ed25519.PublicKey // release signing keys
	AgentMarkers []string            // paths that show an installed agent; nil off Linux
	Client       *http.Client        // nil means NewClient()
}

// Request describes what update action to take.
type Request struct {
	Version string // "" means the latest release; otherwise a release version, already validated by ParseVersion
	Check   bool   // resolve and compare only
}

// Status is the outcome of a successful update or check.
type Status string

const (
	StatusUpdated   Status = "updated"   // the binary was replaced
	StatusCurrent   Status = "current"   // already this version
	StatusNewer     Status = "newer"     // this CLI is newer than the latest release; nothing to do
	StatusAvailable Status = "available" // Check: a different version would be installed
)

// Result is returned by Run on success.
type Result struct {
	Status   Status
	Current  string // Config.Current
	Version  string // the release resolved: latest, or the pinned one
	Path     string // the binary that was or would be replaced, symlinks resolved; "" when Status is not updated
	Previous string // where the previous binary was kept; "" when Status is not updated
}

// Refusal is a failure with fixed text that is safe to show: a refusal before any change, or a verification failure.
type Refusal struct{ Text string }

func (r *Refusal) Error() string { return r.Text }

// ParseVersion returns s and true when s starts with "v" and is a valid semantic release version.
func ParseVersion(s string) (string, bool) {
	if !strings.HasPrefix(s, "v") {
		return "", false
	}
	if _, ok := version.Compare(s, s); !ok {
		return "", false
	}
	return s, true
}

// AssetName returns the release asset file name for goos and goarch.
func AssetName(goos, goarch string) string {
	name := "kedgr-" + goos + "-" + goarch
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// NewClient returns an HTTP client for release downloads. It clones http.DefaultTransport to keep proxy
// settings, sets ResponseHeaderTimeout without capping total download time, refuses https-to-other-scheme
// redirects, and stops after 10 redirects.
func NewClient() *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			for _, prev := range via {
				if strings.EqualFold(prev.URL.Scheme, "https") && !strings.EqualFold(req.URL.Scheme, "https") {
					return errors.New("redirect from https to another scheme is not allowed")
				}
			}
			return nil
		},
	}
}

var latestTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// latest fetches rawURL without following redirects and extracts the stable release tag from its Location path.
func latest(ctx context.Context, client *http.Client, rawURL string) (string, error) {
	host := "the release site"
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		host = u.Host
	}
	r13 := &Refusal{Text: "could not read the latest release from " + host}

	if client == nil {
		client = NewClient()
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", r13
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		return "", fmt.Errorf("reading the latest release from %s: %w", host, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return "", r13
	}
	loc := resp.Header.Get("Location")
	if loc == "" {
		return "", r13
	}
	locURL, err := url.Parse(loc)
	if err != nil {
		return "", r13
	}
	_, tag, ok := strings.Cut(locURL.EscapedPath(), "/releases/tag/")
	if !ok || !latestTag.MatchString(tag) {
		return "", r13
	}
	return tag, nil
}
