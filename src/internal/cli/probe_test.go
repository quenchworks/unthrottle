package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbe(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metrics":
			_, _ = w.Write([]byte("unthrottle_cpu_periods_total 1\n"))
		case "/empty":
			_, _ = w.Write([]byte("go_goroutines 7\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for path, wantOK := range map[string]bool{"/metrics": true, "/empty": false, "/missing": false} {
		cmd := probeCmd()
		cmd.SetArgs([]string{"--wait=0", srv.URL + path})
		cmd.SetOut(io.Discard)
		if err := cmd.Execute(); (err == nil) != wantOK {
			t.Errorf("%s: err = %v, want ok = %v", path, err, wantOK)
		}
	}
}
