package agent

import "berthy/internal/api"

// scopeLevels orders token scopes. It is the one table for dispatch, read routes and the approval gate.
var scopeLevels = map[string]int{"read": 1, "deploy": 2, "admin": 3}

// scopeAllows reports whether a token of scope have may use a route that needs scope need. An unknown scope on either side
// allows nothing.
func scopeAllows(have, need string) bool {
	return scopeLevels[need] > 0 && scopeLevels[have] >= scopeLevels[need]
}

// adminOptions reports whether a deploy request asks for an option only an administrator token may use.
func adminOptions(req api.DeployRequest) bool {
	return req.Adopt || req.RevertSchema || req.ReplaceExisting || req.AllowRecreate
}
