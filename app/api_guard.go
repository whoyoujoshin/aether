package app

import (
	"mime"
	"net/http"
)

// guardGatewayMethods sits in front of the REST API (the SDK's gRPC
// gateway, grpc-gateway v1.16.0, which gets no fixes:
// GHSA-6gx8-r37x-4vw8). That gateway lets a form-encoded POST stand in
// for any other method: with X-HTTP-Method-Override it takes the header's
// method, and without it it falls back to whatever route matches the path
// (runtime/mux.go, "Always allow fallback to POST"). Either way a POST
// reaches a GET route, which slips past a proxy rule that allows or
// refuses requests by method. No Cosmos REST route takes a form body (the
// POST routes take JSON), so such a request is refused with 415, and the
// override header is dropped from every request. Off the consensus path:
// it only runs when [api] enable is set.
func guardGatewayMethods(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-HTTP-Method-Override")
		if r.Method == http.MethodPost {
			if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err == nil && mt == "application/x-www-form-urlencoded" {
				http.Error(w, "form-encoded requests are not accepted; send JSON", http.StatusUnsupportedMediaType)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}
