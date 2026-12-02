package engine

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// ImageContent is an image as Compose identifies it: the image ID, its flat platform, and the per-manifest data the
// daemon reports from API 1.48 (nil below that, and nil when the image store reports none).
type ImageContent struct {
	ID, OS, Architecture, Variant string
	Manifests                     []ImageManifest
}

// ImageManifest is one entry of an image inspect's Manifests list.
type ImageManifest struct {
	ID, Kind  string // Kind is "image", "attestation" or "unknown"
	Available bool
	Platform  *Platform // ImageData.Platform; nil when the daemon gives no image data
}

// Platform is an OCI platform as the daemon reports it.
type Platform struct{ OS, Architecture, Variant string }

// manifestsAPI is the first API version whose image inspect reports manifests, as Compose's manifestsSupported checks.
const manifestsAPI = "1.48"

// InspectImageContent reads the daemon's API version from /version. From 1.48 it inspects ref with
// GET /v1.48/images/{ref}/json?manifests=1; below that with the usual /v1.44 inspect and no manifests, as Compose does.
// The classic image store answers without Manifests even when asked, and Manifests then stays nil.
func (e *Engine) InspectImageContent(ctx context.Context, ref string) (ImageContent, error) {
	p, err := refPath(ref)
	if err != nil {
		return ImageContent{}, err
	}
	var v struct{ APIVersion string }
	if err = e.Get(ctx, "/version", &v); err != nil {
		return ImageContent{}, err
	}
	cmp, ok := CompareAPIVersion(v.APIVersion, manifestsAPI)
	if !ok {
		return ImageContent{}, fmt.Errorf("invalid Docker API version") //nolint:staticcheck // Docker is a proper name.
	}
	var x struct {
		Id, Os, Architecture, Variant string
		Manifests                     []struct {
			ID, Kind  string
			Available bool
			ImageData *struct {
				Platform *struct{ OS, Architecture, Variant string }
			}
		}
	}
	version, path := dockerAPI, "/images/"+p+"/json"
	if cmp >= 0 {
		version, path = "v"+manifestsAPI, path+"?manifests=1"
	}
	if err = e.jsonRequestAt(ctx, version, "GET", path, nil, nil, &x); err != nil {
		return ImageContent{}, err
	}
	out := ImageContent{ID: x.Id, OS: x.Os, Architecture: x.Architecture, Variant: x.Variant}
	if cmp < 0 {
		return out, nil
	}
	for _, m := range x.Manifests {
		im := ImageManifest{ID: m.ID, Kind: m.Kind, Available: m.Available}
		if m.ImageData != nil && m.ImageData.Platform != nil {
			im.Platform = &Platform{OS: m.ImageData.Platform.OS, Architecture: m.ImageData.Platform.Architecture, Variant: m.ImageData.Platform.Variant}
		}
		out.Manifests = append(out.Manifests, im)
	}
	return out, nil
}

// CompareAPIVersion compares two Docker API versions of the form MAJOR.MINOR. It reports false when either is malformed.
func CompareAPIVersion(a, b string) (int, bool) {
	parse := func(v string) (int, int, bool) {
		major, minor, found := strings.Cut(v, ".")
		if !found || major == "" || minor == "" || strings.Trim(major, "0123456789") != "" || strings.Trim(minor, "0123456789") != "" {
			return 0, 0, false
		}
		m, err := strconv.Atoi(major)
		if err != nil {
			return 0, 0, false
		}
		n, err := strconv.Atoi(minor)
		return m, n, err == nil
	}
	am, an, aOK := parse(a)
	bm, bn, bOK := parse(b)
	if !aOK || !bOK {
		return 0, false
	}
	if am != bm {
		return am - bm, true
	}
	return an - bn, true
}
