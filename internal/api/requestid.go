package api

import "regexp"

var requestID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidRequestID reports whether s can name a request in a URL path and in printed guidance: 1 to 128 letters, digits, '.', '_'
// or '-', starting with a letter or digit so it is never read as a flag. The CLI makes 32 hex digits, so every id it makes is
// valid.
func ValidRequestID(s string) bool {
	return requestID.MatchString(s)
}
