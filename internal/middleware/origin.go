package middleware

import "net/http"

// NewOriginValidator returns a CheckOrigin function suitable for use with
// gorilla/websocket's Upgrader. The returned function enforces the following
// rules based on the provided allowedOrigins slice:
//
//  1. Empty slice → always return false (fail-closed, every request is rejected).
//  2. Slice contains only "*" → always return true (allow all origins, including
//     requests where the Origin header is absent).
//  3. Slice contains "*" alongside specific origins → "*" is ignored; only exact
//     matches against the specific origins are permitted.
//  4. Otherwise → return true only when the request's Origin header exactly
//     matches one of the configured values (case-sensitive, full string
//     comparison). An absent Origin header is treated as no match.
func NewOriginValidator(allowedOrigins []string) func(r *http.Request) bool {
	// Rule 1: empty configuration → fail-closed.
	if len(allowedOrigins) == 0 {
		return func(r *http.Request) bool { return false }
	}

	// Separate the wildcard from specific origins.
	hasWildcard := false
	specific := make([]string, 0, len(allowedOrigins))
	for _, o := range allowedOrigins {
		if o == "*" {
			hasWildcard = true
		} else {
			specific = append(specific, o)
		}
	}

	// Rule 2: only "*" present → allow everything.
	if hasWildcard && len(specific) == 0 {
		return func(r *http.Request) bool { return true }
	}

	// Rules 3 & 4: match against specific origins only (wildcard is ignored when
	// specific origins are also present).
	return func(r *http.Request) bool {
		origin := r.Header.Get("Origin")
		if origin == "" {
			return false
		}
		for _, allowed := range specific {
			if origin == allowed {
				return true
			}
		}
		return false
	}
}
