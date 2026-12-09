package manifest

import "regexp"

// Placement is the manifest's placement block as written. Validate refuses any shape but exactly one of Server and Labels.
type Placement struct {
	Server string            `json:"server,omitempty" yaml:"server,omitempty"`
	Labels map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
}

// ConnectorPlacement is the managed connector's placement block: a Placement, or every_server with optional labels. It
// spells out Placement's fields rather than embedding it, because the shape walk, the JSON Schema and the key registry read
// only named fields.
type ConnectorPlacement struct {
	Server      string            `json:"server,omitempty" yaml:"server,omitempty"`
	Labels      map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`
	EveryServer bool              `json:"every_server,omitempty" yaml:"every_server,omitempty"`
}

// labelKey is the grammar of a node label key in a placement.
var labelKey = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$`)
