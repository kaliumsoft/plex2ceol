package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestIngressProxyOnly(t *testing.T) {
	handler := Ingress(nil, nil, fstest.MapFS{})
	for _, c := range []struct {
		remote string
		want   int
	}{
		{"172.30.32.2:45678", http.StatusOK},
		{"192.168.1.20:45678", http.StatusForbidden},
		{"127.0.0.1:45678", http.StatusForbidden},
		{"invalid", http.StatusForbidden},
	} {
		r := httptest.NewRequest("GET", "/healthz", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", "172.30.32.2")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("remote=%s status=%d want=%d", c.remote, w.Code, c.want)
		}
	}
	// Supervisor authenticated the request. Its browser Origin can differ from
	// the internal Host used on the ingress hop.
	r := httptest.NewRequest("POST", "/api/control", strings.NewReader("invalid JSON"))
	r.RemoteAddr = "172.30.32.2:45678"
	r.Header.Set("Origin", "https://homeassistant.example")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("proxied command status %d", w.Code)
	}
}
