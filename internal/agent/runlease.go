package agent

import (
	"errors"
	"net/url"
	"strconv"

	"berthy/internal/state"
)

// maxRunApps bounds the apps a deploy run may announce.
const maxRunApps = 1000

var errInvalidRunLease = errors.New("invalid run lease query")

// parseRunLease reads run=N or lease=ID from the query of a change request. A read route keeps its own query keys
// (jobs/{name}/logs uses run=), so a route without a kind is not parsed. Only a deploy takes either key, once, and never both.
func parseRunLease(q url.Values, row *envRoute) (state.RunLease, error) {
	if row.kind == "" {
		return state.RunLease{}, nil
	}
	runs, leases := q["run"], q["lease"]
	if len(runs) == 0 && len(leases) == 0 {
		return state.RunLease{}, nil
	}
	if row.kind != "deploy" || len(runs)+len(leases) != 1 {
		return state.RunLease{}, errInvalidRunLease
	}
	if len(leases) == 1 {
		if !validLease(leases[0]) {
			return state.RunLease{}, errInvalidRunLease
		}
		return state.RunLease{ID: leases[0]}, nil
	}
	apps, ok := runApps(runs[0])
	if !ok {
		return state.RunLease{}, errInvalidRunLease
	}
	return state.RunLease{Apps: apps}, nil
}

// runApps reads a count of apps written as a plain decimal in 1..maxRunApps: no sign, no leading zero.
func runApps(s string) (int, bool) {
	if s == "" || len(s) > len(strconv.Itoa(maxRunApps)) || s[0] < '1' || s[0] > '9' {
		return 0, false
	}
	for i := 1; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n <= maxRunApps
}

// validLease reports whether s can name a run lease: an operation id, which is 32 lowercase hex characters.
func validLease(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && (s[i] < 'a' || s[i] > 'f') {
			return false
		}
	}
	return true
}
