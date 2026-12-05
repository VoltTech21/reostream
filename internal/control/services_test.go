package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

func TestDescribeServices(t *testing.T) {
	cases := map[string]baichuan.Services{
		"":                         {},
		"the web page (HTTPS)":     {HTTPS: true},
		"the web page (HTTP)":      {HTTP: true},
		"RTSP for the second lens": {RTSP: true},
		"the web page (HTTPS) and RTSP for the second lens": {HTTPS: true, RTSP: true},
	}
	for want, on := range cases {
		if got := describeServices(on); got != want {
			t.Errorf("%+v: got %q, want %q", on, got, want)
		}
	}
}

// The netport form's back value only ever names a settings category, so
// the redirect stays on the camera's own page.
func TestIsCatName(t *testing.T) {
	for _, c := range []string{"lights", "audio", "ptz"} {
		if !isCatName(c) {
			t.Errorf("%q refused", c)
		}
	}
	for _, c := range []string{"", "../x", "//evil.example", "Lights", "a b", "network?x=1"} {
		if isCatName(c) {
			t.Errorf("%q accepted", c)
		}
	}
}

// A camera whose web page is off gets a button to turn it on, which comes
// back to the same tab, instead of a "could not connect" error.
func TestASettingsTabWithTheWebPageOffOffersToTurnItOn(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"),
		CGIDial: noWebAPI(t),
		Dial: func(context.Context, Camera) (*baichuan.Conn, error) {
			return nil, errors.New("no media port in this test")
		}})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	resp, err := http.Get(ts.URL + "/cameras/cam1/settings/streams")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(raw)
	for _, want := range []string{"Turn on the web page", `name="service" value="web"`, `name="back" value="streams"`} {
		if !strings.Contains(body, want) {
			t.Errorf("streams tab lacks %q", want)
		}
	}
	if strings.Contains(body, "could not connect: cgi") {
		t.Error("the web page being off is still shown as a connection failure")
	}
}
