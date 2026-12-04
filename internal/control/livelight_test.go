package control

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

// The page's poll gets the light the camera last pushed, without reading
// the camera; a battery camera is never read; a command makes a read
// state stale but not a pushed one.
func TestFloodlightNowAnswersFromThePushedState(t *testing.T) {
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	now := func() (known, lit bool) {
		resp, err := ts.Client().Get(ts.URL + "/cameras/one/floodlight/now")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v struct{ Known, Lit bool }
		json.NewDecoder(resp.Body).Decode(&v)
		return v.Known, v.Lit
	}
	s.lightPushed("one", true)
	if k, l := now(); !k || !l {
		t.Fatalf("pushed lit, poll says known=%v lit=%v", k, l)
	}
	s.lightPushed("one", false)
	if _, l := now(); l {
		t.Fatal("pushed out, poll still says lit")
	}
	s.lights.forget("one")
	if st, ok := s.lights.get("one"); !ok || !st.Live {
		t.Fatal("a command dropped the camera's own report")
	}
	s.lights.dropLive()
	s.lights.set("one", lightState{Known: true, Lit: true, At: time.Now()})
	s.lights.forget("one")
	if _, ok := s.lights.get("one"); ok {
		t.Fatal("a command left a read state in place")
	}
}
