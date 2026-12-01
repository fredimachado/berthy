package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

// encryptYAML is a manifest with one command backup, with an encrypt line for encrypt. An empty encrypt writes no line.
func encryptYAML(encrypt string) string {
	line := ""
	if encrypt != "" {
		line = "    encrypt: " + encrypt + "\n"
	}
	return `project: demo
network: demo
apps:
  api:
    kind: image
    image: ghcr.io/acme/api
    roles:
      web: {}
destinations:
  offsite:
    type: s3
    endpoint: https://s3.example.com
    bucket: backups
    access_key_secret: S3_ACCESS_KEY
    secret_key_secret: S3_SECRET_KEY
backups:
  dump:
    app: api
    role: web
    command: [sh, -c, 'echo dump']
    destination: offsite
` + line
}

func TestBackupEncryptIsReadFromTheManifest(t *testing.T) {
	m, err := loadYAML(t, encryptYAML("true"))
	if err != nil {
		t.Fatal(err)
	}
	if !m.Backups["dump"].Encrypt {
		t.Fatal("encrypt: true did not set Encrypt")
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"encrypt":true`) {
		t.Fatalf("an encrypted backup marshals without the key: %s", b)
	}

	m, err = loadYAML(t, encryptYAML(""))
	if err != nil {
		t.Fatal(err)
	}
	if m.Backups["dump"].Encrypt {
		t.Fatal("a backup without encrypt is encrypted")
	}
	if b, err = json.Marshal(m); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "encrypt") {
		t.Fatalf("a backup without encrypt marshals with the key: %s", b)
	}

	if _, err := loadYAML(t, encryptYAML(`"yes"`)); err == nil {
		t.Fatal(`encrypt: "yes" was accepted`)
	}
}
