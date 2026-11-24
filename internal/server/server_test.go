package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func get(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	b, _ := io.ReadAll(rec.Result().Body)
	return rec.Code, string(b)
}

func TestHealthz(t *testing.T) {
	h := New(Deps{Ready: func(context.Context) error { return errors.New("down") }})
	if code, body := get(t, h, "/healthz"); code != 200 || body != "ok" {
		t.Fatalf("healthz = %d %q, want 200 \"ok\" even when not ready", code, body)
	}
}

func TestReadyz(t *testing.T) {
	ready := New(Deps{Ready: func(context.Context) error { return nil }})
	if code, body := get(t, ready, "/readyz"); code != 200 || body != "ready" {
		t.Fatalf("readyz (ready) = %d %q", code, body)
	}
	notReady := New(Deps{Ready: func(context.Context) error { return errors.New("db closed") }})
	if code, body := get(t, notReady, "/readyz"); code != 503 || body != "not ready" {
		t.Fatalf("readyz (not ready) = %d %q", code, body)
	}
}
