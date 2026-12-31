package control

import (
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// The PTZ tab only exists for a camera whose support block says PTZ, which
// a test camera can't give, so the tab's view is tested directly.
func TestPTZTabShowsFrigateBlockWhenONVIFOn(t *testing.T) {
	cfg := writeTestConfig(t, "cam1")
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, append(b, []byte("\n[rtsp]\nusername = \"frigate\"\npassword = \"pw\"\n[onvif]\nlisten = \"0.0.0.0:9563\"\n")...), 0o600)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: cfg})
	s.savePtzFacts("cam1", ptzFacts{PanTilt: true, Location3D: true})
	cam, _ := s.byName("cam1")
	v := s.onvifViewFor(httptest.NewRequest("GET", "http://192.0.2.5:8562/cameras/cam1/settings/ptz", nil), cam)
	if !v.On || v.Port != "9563" || v.Host != "192.0.2.5" || !v.Known || !v.Autotrack {
		t.Fatalf("view %+v", v)
	}
}

func TestPTZTabSaysONVIFIsOff(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1")})
	cam, _ := s.byName("cam1")
	if v := s.onvifViewFor(httptest.NewRequest("GET", "/", nil), cam); v.On {
		t.Fatalf("view %+v with no [onvif]", v)
	}
}

// A battery camera's Live tab leaves its presets unread so as not to wake
// it, so the tab tells the user to read them.
func TestPTZTabTellsABatteryCameraToReadPresets(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: backendConfig(t)})
	b, _ := os.ReadFile(s.opts.ConfigPath)
	os.WriteFile(s.opts.ConfigPath, append(b, []byte("\n[onvif]\nallow_no_password = true\n")...), 0o600)
	cam, _ := s.byName("argus")
	if v := s.onvifViewFor(httptest.NewRequest("GET", "/", nil), cam); !v.Sleeps {
		t.Fatalf("view %+v for a battery camera", v)
	}
}

// #79: with [onvif] open and no [rtsp] login, Frigate still needs a user
// and password in its block, or its ONVIF library fails with "bad argument
// type: NoneType(None)". The tab shows the block with placeholders filled in.
func TestPTZTabFillsInAFrigateLoginWhenONVIFIsOpen(t *testing.T) {
	cfg := writeTestConfig(t, "cam1")
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, append(b, []byte("\n[onvif]\nallow_no_password = true\n")...), 0o600)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: cfg})
	cam, _ := s.byName("cam1")
	if v := s.onvifViewFor(httptest.NewRequest("GET", "/", nil), cam); !v.On || !v.Open {
		t.Fatalf("view %+v, want On and Open", v)
	}
	tpl, err := templateFS.ReadFile("templates/camera.html")
	if err != nil {
		t.Fatal(err)
	}
	text := string(tpl)
	open := text[strings.Index(text, "{{if .ONVIF.Open}}"):]
	open = open[:strings.Index(open, "{{else}}")]
	if !strings.Contains(open, "user: frigate") || !strings.Contains(open, "password: frigate") {
		t.Fatalf("the open-ONVIF block does not fill in a login:\n%s", open)
	}
}

func TestPTZTabIsNotOpenWithAnRTSPLogin(t *testing.T) {
	cfg := writeTestConfig(t, "cam1")
	b, _ := os.ReadFile(cfg)
	os.WriteFile(cfg, append(b, []byte("\n[rtsp]\nusername = \"frigate\"\npassword = \"pw\"\n[onvif]\nallow_no_password = true\n")...), 0o600)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: cfg})
	cam, _ := s.byName("cam1")
	if v := s.onvifViewFor(httptest.NewRequest("GET", "/", nil), cam); v.Open {
		t.Fatalf("view %+v: with an [rtsp] login the block must ask for it", v)
	}
}
