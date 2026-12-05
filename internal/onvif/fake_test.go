package onvif

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeBackend records what reaches it.
type fakeBackend struct {
	mu      sync.Mutex
	calls   []string
	status  Status
	presets []Preset
}

func (f *fakeBackend) rec(format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *fakeBackend) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeBackend) Profiles() []Profile {
	return []Profile{
		{Token: "back_yard", Name: "back_yard", Width: 3840, Height: 2160, Encoding: "H265", PanTilt: true, Zoom: true, FOV: true, AbsoluteZoom: true},
		{Token: "porch", Name: "porch", Width: 1920, Height: 1080, Encoding: "H264", PanTilt: true},
	}
}

func (f *fakeBackend) has(token string) error {
	for _, p := range f.Profiles() {
		if p.Token == token {
			return nil
		}
	}
	return ErrNoProfile
}

func (f *fakeBackend) StreamURI(token string) (string, error) {
	if err := f.has(token); err != nil {
		return "", err
	}
	return "rtsp://192.0.2.1:8561/" + token, nil
}

func (f *fakeBackend) Continuous(_ context.Context, token string, pan, tilt, zoom float64) error {
	f.rec("Continuous %s %g %g %g", token, pan, tilt, zoom)
	return f.has(token)
}

func (f *fakeBackend) Stop(_ context.Context, token string) error {
	f.rec("Stop %s", token)
	return f.has(token)
}

func (f *fakeBackend) Relative(_ context.Context, token string, x, y, zoom float64) error {
	f.rec("Relative %s %g %g %g", token, x, y, zoom)
	return f.has(token)
}

func (f *fakeBackend) AbsoluteZoom(_ context.Context, token string, z float64) error {
	f.rec("AbsoluteZoom %s %g", token, z)
	return f.has(token)
}

func (f *fakeBackend) Presets(_ context.Context, token string) ([]Preset, error) {
	return f.presets, f.has(token)
}

func (f *fakeBackend) GotoPreset(_ context.Context, token, preset string) error {
	f.rec("GotoPreset %s %s", token, preset)
	return f.has(token)
}

func (f *fakeBackend) SetPreset(_ context.Context, token, preset, name string) (string, error) {
	f.rec("SetPreset %s %q %s", token, preset, name)
	return "7", f.has(token)
}

func (f *fakeBackend) RemovePreset(_ context.Context, token, preset string) error {
	f.rec("RemovePreset %s %s", token, preset)
	return f.has(token)
}

func (f *fakeBackend) Status(token string) (Status, error) {
	return f.status, f.has(token)
}

var nonceN int
var nonceMu sync.Mutex

// call sends one SOAP request to path, logged in, and returns the status
// and body.
func call(t *testing.T, ts *httptest.Server, path, body string) (int, string) {
	t.Helper()
	nonceMu.Lock()
	nonceN++
	n := nonceN
	nonceMu.Unlock()
	hdr := digestHeader("frigate", "s3cret", fmt.Sprintf("nonce-%d-%d", time.Now().UnixNano(), n), time.Now().UTC().Format("2006-01-02T15:04:05Z"))
	return post(t, ts, path, envelopeWith(hdr, body))
}

func post(t *testing.T, ts *httptest.Server, path, env string) (int, string) {
	t.Helper()
	resp, err := http.Post(ts.URL+path, "application/soap+xml; charset=utf-8", strings.NewReader(env))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func newTestServer(t *testing.T) (*fakeBackend, *httptest.Server) {
	t.Helper()
	f := &fakeBackend{}
	ts := httptest.NewServer(New(f, "frigate", "s3cret", false).Handler())
	t.Cleanup(ts.Close)
	return f, ts
}

func mustContain(t *testing.T, body string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(body, w) {
			t.Errorf("reply lacks %s\n%s", w, body)
		}
	}
}

type wildBackend struct{ fakeBackend }

func (w *wildBackend) StreamURI(token string) (string, error) {
	return "rtsp://0.0.0.0:8561/" + token, w.has(token)
}

func httptestServer(t *testing.T, h http.Handler) *httptest.Server {
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}
