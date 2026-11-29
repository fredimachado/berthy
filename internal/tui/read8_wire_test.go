package tui

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemainingReadResponseWire(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("..", "api", "testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	info := strings.ReplaceAll(strings.ReplaceAll(read("read8-agent-unprotected.golden"), "{{HOST}}", "box"), "{{VERSION}}", "v1")
	df := strings.ReplaceAll(strings.ReplaceAll(read("read8-df.golden"), "{{HOST}}", `[{"path":"/","total":100,"available":50,"inodes_total":20,"inodes_free":10}]`), "{{HOST_STATUS}}", `"available"`)
	c, _ := agentServer(t, map[string]http.HandlerFunc{
		"/v1/projects/demo/environments/prod/agent": jsonReply(info),
		"/v1/projects/demo/environments/prod/df":    jsonReply(df),
	})
	got, ok := c.fetchInfo()().(infoMsg)
	if !ok || got.Hostname != "box" || got.Environment != "lab" || got.Protected {
		t.Fatalf("info %+v", got)
	}
	disk, ok := c.fetchDF()().(dfMsg)
	if !ok || disk.Docker.LayersSize != 12 || len(disk.Docker.Containers) != 1 || disk.Docker.Containers[0].SizeRw != 3 || len(disk.Host) != 1 {
		t.Fatalf("disk %+v", disk)
	}
}
