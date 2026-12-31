package control

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakecam"
)

// #77: the streaming port's /<cam>_sub.jpg is the camera's own JPEG, and a
// second ask inside the reuse window is answered without a new snap.
func TestStreamStillServesTheCamerasJPEGAndReusesIt(t *testing.T) {
	stills.mu.Lock()
	stills.m = nil
	stills.mu.Unlock()
	cam := fakecam.New(t, snapFixture(t, testJPEG))
	var dials atomic.Int32
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"), Dial: func(ctx context.Context, c Camera) (*baichuan.Conn, error) {
		dials.Add(1)
		return dialFake(cam)(ctx, c)
	}})
	h := StreamStill(s, true)
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cam1_sub.jpg", nil))
		if w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), testJPEG) || w.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("ask %d: %d %q, %d bytes", i+1, w.Code, w.Header().Get("Content-Type"), w.Body.Len())
		}
	}
	if n := dials.Load(); n != 1 {
		t.Fatalf("%d snaps for two asks inside the reuse window, want 1", n)
	}
	key := baichuan.AESKey(testSnapNonce, "")
	if sent := sentSetConfigBody(t, cam, baichuan.MsgIDSnap, key); !strings.Contains(sent, "<streamType>sub</streamType>") {
		t.Errorf("_sub.jpg asked for the wrong stream:\n%s", sent)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/nope.jpg", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown camera: %d", w.Code)
	}
}

// Without an [rtsp] login the route is not there, and nothing dials: on an
// open port anyone could keep a battery camera awake.
func TestStreamStillNeedsTheRTSPLogin(t *testing.T) {
	var dials atomic.Int32
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"), Dial: func(ctx context.Context, c Camera) (*baichuan.Conn, error) {
		dials.Add(1)
		return nil, context.Canceled
	}})
	for _, h := range []http.Handler{StreamStill(s, false), StreamStill(nil, true)} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/cam1.jpg", nil))
		if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "[rtsp]") {
			t.Fatalf("without a login: %d %q", w.Code, w.Body.String())
		}
	}
	if dials.Load() != 0 {
		t.Fatal("a still with no login asked the camera")
	}
	if !HandlesStill(httptest.NewRequest(http.MethodGet, "/cam1.jpg", nil)) || HandlesStill(httptest.NewRequest(http.MethodGet, "/cam1.ts", nil)) || HandlesStill(httptest.NewRequest(http.MethodGet, "/cameras/cam1/snapshot.jpg", nil)) {
		t.Fatal("HandlesStill picks the wrong paths")
	}
}
