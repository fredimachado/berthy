package deploy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"kedgr/internal/engine"
)

// unlistedContainers is a run session server that answers its hello but cannot list its containers.
type unlistedContainers struct{ *runSessionFake }

func (unlistedContainers) InventoryContainers(context.Context) ([]engine.InventoryContainer, error) {
	return nil, errors.New("connection reset by peer while listing /srv/secret")
}

// A server whose Host answers but whose container list fails is logged with a fixed line that names it, and the servers
// after it are still cleaned (F7). The caller still learns that the cleanup was incomplete.
func TestOrphanCleanupNamesAServerItCannotList(t *testing.T) {
	c, fa := runSessionFixture(t)
	fc := newRunSessionFake()
	var logs bytes.Buffer
	c.Log = slog.New(slog.NewJSONHandler(&logs, nil))
	fa.labels["mine-a"] = map[string]string{"kedgr.environment": "test", "kedgr.session": "a", "kedgr.oneoff": "session"}
	fc.labels["mine-c"] = map[string]string{"kedgr.environment": "test", "kedgr.session": "c", "kedgr.oneoff": "session"}
	c.Hosts = namedServers{agent: "a", hosts: map[string]Host{"a": fa, "b": unlistedContainers{newRunSessionFake()}, "c": fc}}
	if err := c.RemoveOrphanSessions(context.Background()); err == nil || err.Error() != "session cleanup unavailable" {
		t.Fatalf("cleanup: %v, want the fixed failure", err)
	}
	_, keptA := fa.labels["mine-a"]
	_, keptC := fc.labels["mine-c"]
	if keptA || keptC {
		t.Fatalf("left on a %v, on c %v, want both removed", keptA, keptC)
	}
	var lines []map[string]any
	for line := range strings.Lines(logs.String()) {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, record)
	}
	if len(lines) != 1 || lines[0]["msg"] != "session cleanup could not list a server's containers" || lines[0]["server"] != "b" || len(lines[0]) != 4 {
		t.Fatalf("log %v, want one fixed line for server b", lines)
	}
}
