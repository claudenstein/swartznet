package httpapi

import "net/http"

// withSecurityHeaders sets anti-framing and content-type headers on every
// response. The CSRF guard stops forged cross-origin requests, but a hostile
// page could still embed this UI in an iframe and overlay it so the user's own
// click performs a same-origin action (remove with forget, unfollow, ...).
// The embedded UI uses no inline script, style attribute or external origin,
// so the strict CSP costs nothing.
func withSecurityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
