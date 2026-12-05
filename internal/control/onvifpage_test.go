package control

import (
	"net/http/httptest"
	"os"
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
