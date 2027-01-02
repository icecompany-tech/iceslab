// Package cors is @fastify/cors 11.3.1 as the old backend configures it (app.ts:263):
// a list of origins, credentials, the panel's methods and strict preflight. The old
// backend puts these headers on every answer it gives, refusals included, and answers
// every OPTIONS before its gates, so what this process answers itself has to as well.
// A request passed on gets them from the old backend and never from here.
package cors

import (
	"net/http"
	"slices"
)

const allowMethods = "GET, HEAD, POST, PUT, PATCH, DELETE, OPTIONS"

// Policy is the configured origins.
type Policy struct {
	origins []string
}

// New makes a policy. An origin is compared whole, as the plugin compares a string.
func New(origins []string) Policy {
	return Policy{origins: origins}
}

// Apply writes the headers every answer carries.
func (p Policy) Apply(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Add("Vary", "Origin")
	if origin := r.Header.Get("Origin"); origin != "" && slices.Contains(p.origins, origin) {
		h.Set("Access-Control-Allow-Origin", origin)
	}
	h.Set("Access-Control-Allow-Credentials", "true")
}

// IsPreflight says whether the plugin answers this request by itself: any OPTIONS,
// valid preflight or not, stops there before the gates.
func IsPreflight(r *http.Request) bool {
	return r.Method == http.MethodOptions
}

// Wrap serves a route answered here: the headers, and OPTIONS answered in the hook.
func (p Policy) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.Apply(w, r)
		if !IsPreflight(r) {
			next.ServeHTTP(w, r)
			return
		}
		if r.Header.Get("Origin") == "" || r.Header.Get("Access-Control-Request-Method") == "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("Invalid Preflight Request"))
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Methods", allowMethods)
		h.Set("Vary", "Origin, Access-Control-Request-Headers")
		if requested, ok := r.Header["Access-Control-Request-Headers"]; ok {
			h["Access-Control-Allow-Headers"] = requested
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
