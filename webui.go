package ultron

import (
	"net/http"
)

// webUI returns the handler of the Web interface, which the Controller
// serves at / (every path outside /api/ and /metrics).
//
// This is the mount point of the embedded Web interface: its build output
// is to be embedded with go:embed and served from here, falling back to its
// index.html for the paths of the single-page application. Until then, /
// serves a page that points to the REST interface.
func webUI() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(placeholderPage))
	})
}

const placeholderPage = `<!DOCTYPE html>
<html lang="en">
<head><meta charset="utf-8"><title>ultron</title></head>
<body>
<h1>ultron</h1>
<p>This Controller serves its REST interface under <a href="/api/v1/openapi.json">/api/v1/</a> and its metrics at <a href="/metrics">/metrics</a>.</p>
</body>
</html>
`
