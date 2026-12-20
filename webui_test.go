package ultron

import (
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jacexh/ultron/v3/internal/webui"
)

func serveWebUI(t *testing.T, method, path string) (*http.Response, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	webUI().ServeHTTP(rec, httptest.NewRequest(method, path, nil))
	resp := rec.Result()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestWebUIServesTheEmbeddedBuild(t *testing.T) {
	index, err := fs.ReadFile(webui.FS(), "index.html")
	if err != nil {
		t.Fatalf("the build has no index.html: %v", err)
	}
	for _, path := range []string{"/", "/workers", "/workers/"} {
		resp, body := serveWebUI(t, http.MethodGet, path)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || body != string(index) {
			t.Errorf("GET %s: status %d, %s; want the index.html of the build", path, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}

	assets, err := fs.ReadDir(webui.FS(), "assets")
	if err != nil || len(assets) == 0 {
		t.Fatalf("the build has no assets: %v", err)
	}
	var script string
	for _, a := range assets {
		if strings.HasSuffix(a.Name(), ".js") {
			script = "/assets/" + a.Name()
		}
	}
	if script == "" {
		t.Fatal("the build has no script")
	}
	resp, _ := serveWebUI(t, http.MethodGet, script)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "javascript") {
		t.Errorf("GET %s: status %d, %s; want the script", script, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("GET %s: Cache-Control %q; want hashed assets cached for good", script, resp.Header.Get("Cache-Control"))
	}

	if resp, _ := serveWebUI(t, http.MethodGet, "/assets/missing.js"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /assets/missing.js: status %d; want 404, not the index", resp.StatusCode)
	}
	if resp, _ := serveWebUI(t, http.MethodPost, "/"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /: status %d; want 405", resp.StatusCode)
	}
}
