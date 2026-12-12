// Package console serves the browser UI. It is static files embedded in the
// binary: no build step, no third-party scripts, nothing fetched from another
// origin. All data comes from the same-origin REST API using a bearer token the
// user pastes in, which the page keeps in memory only.
package console

import (
	"embed"
	"io/fs"
	"net/http"
)

//go:embed web
var assets embed.FS

// csp forbids everything except same-origin scripts, styles and API calls:
// no inline script or style, no eval, no framing, no form posts, no plugins.
const csp = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"img-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'; object-src 'none'"

// Handler serves the console under /console/.
func Handler() http.Handler {
	sub, _ := fs.Sub(assets, "web")
	files := http.StripPrefix("/console/", http.FileServerFS(sub))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("Cache-Control", "no-cache") // revalidate: a new release must not be masked by a stale script
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		files.ServeHTTP(w, r)
	})
}
