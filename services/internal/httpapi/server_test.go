package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTelemetryExcludesHealthAndScrapes(t *testing.T) {
	called := 0
	h := Observe(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called++; w.WriteHeader(200) }))
	for _, path := range []string{"/healthz", "/products/1", "/metrics", "/metrics"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if path == "/metrics" && !strings.Contains(w.Body.String(), "supermart_data_requests_total 1\n") {
			t.Fatal(w.Body.String())
		}
	}
	if called != 2 {
		t.Fatalf("downstream invoked %d times", called)
	}
}
