package agent

import (
	"errors"
	"net/url"
	"strconv"

	"berthy/internal/api"
	"berthy/internal/state"
)

// maxRunApps bounds the apps a deploy run may announce.
const maxRunApps = 1000

var errInvalidRunLease = errors.New("invalid run lease query")

// parseRunLease reads run=N or lease=ID from the raw query of a change request. A read route keeps its own query keys
// (jobs/{name}/logs uses run=), so a route without a kind is not parsed. Only a deploy takes either key, once, and never both.
// A query that does not decode is refused: URL.Query drops a pair it cannot decode, which would turn a run deploy into a plain one.
func parseRunLease(rawQuery string, row *envRoute) (state.RunLease, error) {
	if row.kind == "" {
		return state.RunLease{}, nil
	}
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return state.RunLease{}, errInvalidRunLease
	}
	runs, leases := q["run"], q["lease"]
	if len(runs) == 0 && len(leases) == 0 {
		return state.RunLease{}, nil
	}
	if row.kind != "deploy" || len(runs)+len(leases) != 1 {
		return state.RunLease{}, errInvalidRunLease
	}
	if len(leases) == 1 {
		if !api.ValidLease(leases[0]) {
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
