package ultron_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jacexh/ultron/v3"
)

func TestHTTPAttackerFailsOnBadStatusCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/missing" {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	for path, wantErr := range map[string]bool{"/ok": false, "/missing": true} {
		attacker := ultron.NewHTTPAttacker("http",
			ultron.WithClient(srv.Client()),
			ultron.WithPrepareFunc(func(context.Context) (*http.Request, error) {
				return http.NewRequest(http.MethodGet, srv.URL+path, nil)
			}),
			ultron.WithCheckFuncs(ultron.CheckHTTPStatusCode),
		)
		if err := attacker.Fire(context.Background()); (err != nil) != wantErr {
			t.Errorf("GET %s: err = %v, want error: %v", path, err, wantErr)
		}
	}
}
