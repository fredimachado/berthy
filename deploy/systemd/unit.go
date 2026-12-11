// Package systemd carries the systemd unit of the agent, so kedgr setup installs exactly the file the repository ships.
package systemd

import _ "embed"

// Unit is the content of kedgr.service.
//
//go:embed kedgr.service
var Unit []byte

// NodeUnit is the content of kedgr-node.service.
//
//go:embed kedgr-node.service
var NodeUnit []byte
