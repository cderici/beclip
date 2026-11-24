package server

import (
	"context"
	"errors"
	"testing"
)

func TestHealthzAnswersEvenWhenNotReady(t *testing.T) {
	a := newApp(t, func(d *Deps) { d.Ready = func(context.Context) error { return errors.New("down") } })
	c := a.client()
	if res := c.do("GET", "/healthz", "", ""); res.code != 200 || res.body != "ok" {
		t.Fatalf("healthz = %d %q", res.code, res.body)
	}
	if res := c.do("GET", "/readyz", "", ""); res.code != 503 || res.body != "not ready" {
		t.Fatalf("readyz (not ready) = %d %q", res.code, res.body)
	}
}

func TestReadyz(t *testing.T) {
	a := newApp(t)
	if res := a.client().do("GET", "/readyz", "", ""); res.code != 200 || res.body != "ready" {
		t.Fatalf("readyz = %d %q", res.code, res.body)
	}
	a.db.Close()
	if res := a.client().do("GET", "/readyz", "", ""); res.code != 503 {
		t.Fatalf("readyz with closed database = %d", res.code)
	}
}
