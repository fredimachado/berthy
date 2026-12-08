package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kedgr/internal/nodeproto"
)

var testDigest = nodeproto.TokenDigest([]byte("node token"))

func writeNodeFile(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "node.json")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestNodeFileIsStrict(t *testing.T) {
	f, err := LoadFile(writeNodeFile(t, `{"listen":"10.0.0.5:7711","token_digest":"`+testDigest+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Listen != "10.0.0.5:7711" || f.DockerSocket != DefaultDockerSocket || f.TokenDigest != testDigest {
		t.Fatalf("loaded %+v", f)
	}
	f, err = LoadFile(writeNodeFile(t, `{"listen":"[::1]:7711","docker_socket":"/run/docker.sock","token_digest":"`+testDigest+`","compose_command":["docker","compose"]}`))
	if err != nil || f.DockerSocket != "/run/docker.sock" || len(f.ComposeCommand) != 2 {
		t.Fatalf("loaded %+v, %v", f, err)
	}
	for name, content := range map[string]string{
		"an unknown key":         `{"listen":"10.0.0.5:7711","token_digest":"` + testDigest + `","token":"x"}`,
		"a key spelled in caps":  `{"Listen":"10.0.0.5:7711","token_digest":"` + testDigest + `"}`,
		"a duplicate key":        `{"listen":"10.0.0.5:7711","listen":"10.0.0.6:7711","token_digest":"` + testDigest + `"}`,
		"two values":             `{"listen":"10.0.0.5:7711","token_digest":"` + testDigest + `"} {}`,
		"an unspecified listen":  `{"listen":"0.0.0.0:7711","token_digest":"` + testDigest + `"}`,
		"a public listen":        `{"listen":"203.0.113.7:7711","token_digest":"` + testDigest + `"}`,
		"no listen":              `{"token_digest":"` + testDigest + `"}`,
		"a short digest":         `{"listen":"10.0.0.5:7711","token_digest":"` + testDigest[1:] + `"}`,
		"a long digest":          `{"listen":"10.0.0.5:7711","token_digest":"` + testDigest + `0"}`,
		"an uppercase digest":    `{"listen":"10.0.0.5:7711","token_digest":"` + strings.ToUpper(testDigest) + `"}`,
		"a prefixed digest":      `{"listen":"10.0.0.5:7711","token_digest":"sha256:` + testDigest[7:] + `"}`,
		"no digest":              `{"listen":"10.0.0.5:7711"}`,
		"a relative socket path": `{"listen":"10.0.0.5:7711","docker_socket":"docker.sock","token_digest":"` + testDigest + `"}`,
	} {
		if f, err := LoadFile(writeNodeFile(t, content)); err == nil {
			t.Errorf("%s: loaded %+v", name, f)
		}
	}
	if _, err := LoadFile(filepath.Join(t.TempDir(), "absent.json")); err == nil {
		t.Error("an absent file loaded")
	}
}
