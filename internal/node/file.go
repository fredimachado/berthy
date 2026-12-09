// Package node is kedgr node: an authenticated, filtered reverse proxy from the control agent to one server's Docker
// socket. It serves only the requests in nodeproto's allowlist, on Kedgr's own objects, and its own hello and host
// endpoints.
package node

import (
	"fmt"
	"os"
	"path"
	"regexp"

	"kedgr/internal/listenaddr"
	"kedgr/internal/strictjson"
)

// DefaultDockerSocket is the Docker socket a node serves when node.json names none.
const DefaultDockerSocket = "/var/run/docker.sock"

// File is /etc/kedgr/node.json: what kedgr node serves. Decoded strictly (internal/strictjson); mode 0640 root:kedgr.
type File struct {
	Listen         string   `json:"listen"`                    // ADDRESS:PORT; the agent's listen rules (listenaddr.Check)
	DockerSocket   string   `json:"docker_socket"`             // default DefaultDockerSocket
	TokenDigest    string   `json:"token_digest"`              // nodeproto.TokenDigest of the node token
	ComposeCommand []string `json:"compose_command,omitempty"` // 4d; default ["docker","compose"]
}

// tokenDigest is the form of nodeproto.TokenDigest: 64 lowercase hex digits.
var tokenDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// LoadFile reads and checks node.json. An absent docker_socket is DefaultDockerSocket.
func LoadFile(file string) (File, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return File{}, err
	}
	var f File
	if err := strictjson.Unmarshal(b, &f); err != nil {
		return File{}, fmt.Errorf("node file %s: %w", file, err)
	}
	if err := listenaddr.Check(f.Listen); err != nil {
		return File{}, fmt.Errorf("node file %s: %w", file, err)
	}
	if f.DockerSocket == "" {
		f.DockerSocket = DefaultDockerSocket
	}
	if !path.IsAbs(f.DockerSocket) {
		return File{}, fmt.Errorf("node file %s: docker_socket must be an absolute path", file)
	}
	if !tokenDigest.MatchString(f.TokenDigest) {
		return File{}, fmt.Errorf("node file %s: token_digest must be 64 lowercase hex digits", file)
	}
	return f, nil
}
