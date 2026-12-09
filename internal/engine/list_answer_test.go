package engine

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A Docker list is a JSON array. null is no list: it is a malformed answer, never an empty one, so a reader cannot take a
// broken answer for "nothing there" (r1 F6). [] is an empty list. Both decoders that read Docker lists check it: the
// containers and images a prune inventories, a Compose project's containers, and the published ports and nodes read with
// get.
func TestADockerListAnswerMustBeAnArray(t *testing.T) {
	lists := []struct {
		name string
		read func(context.Context, *testDocker) (int, error)
	}{
		{"containers", func(ctx context.Context, d *testDocker) (int, error) {
			x, err := d.InventoryContainers(ctx)
			return len(x), err
		}},
		{"images", func(ctx context.Context, d *testDocker) (int, error) {
			x, err := d.InventoryImages(ctx)
			return len(x), err
		}},
		{"compose containers", func(ctx context.Context, d *testDocker) (int, error) {
			x, err := d.ComposeContainers(ctx, "shop-db")
			return len(x), err
		}},
		{"published ports", func(ctx context.Context, d *testDocker) (int, error) {
			x, err := d.PublishedPorts(ctx)
			return len(x), err
		}},
		{"nodes", func(ctx context.Context, d *testDocker) (int, error) {
			x, err := d.Nodes(ctx)
			return len(x), err
		}},
	}
	// A body is one JSON value: []null and [] followed by anything else are malformed too (r2 F8).
	for _, answer := range []string{"null", " null\n", "[]", " []\n", "[]null", "[] garbage"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, answer) }))
		e := testEngine(&http.Client{Transport: rewriteTransport{base: s.URL}})
		for _, l := range lists {
			n, err := l.read(context.Background(), e)
			if empty := answer == "[]" || answer == " []\n"; empty && (err != nil || n != 0) {
				t.Errorf("%s from %q: %d %v, want an empty list", l.name, answer, n, err)
			} else if !empty && err == nil {
				t.Errorf("%s from %q: %d items and no error, want a malformed answer", l.name, answer, n)
			}
		}
		s.Close()
	}
}
