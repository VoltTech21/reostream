package control

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/homekit"
)

type fakeHomeKit struct {
	mu      sync.Mutex
	applied []*config.Config
	resets  int
	status  homekit.Status
}

func (f *fakeHomeKit) Apply(cfg *config.Config) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, cfg)
	f.status.On = cfg.HomeKit != nil
	return nil
}
func (f *fakeHomeKit) Status() homekit.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}
func (f *fakeHomeKit) Reset() error                       { f.mu.Lock(); f.resets++; f.mu.Unlock(); return nil }
func (f *fakeHomeKit) Alert(camera, kind string, on bool) {}

func postHomeKit(s *Server, path, form string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	if strings.HasSuffix(path, "/reset") {
		s.serveHomeKitReset(w, req)
	} else {
		s.saveHomeKitPage(w, req)
	}
	return w
}

// The page turns HomeKit on and off in the config, keeps a code set by
// hand, and the bridge and the alert relay follow; the camera alerts reach
// the bridge only while it is on.
func TestTheHomeKitPageTurnsItOnAndOff(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	base := "listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n"
	os.WriteFile(path, []byte(base+"\n[homekit]\npin = \"135-79-246\"\n"), 0o600)
	s := newTestServer(t, noCamera(Options{ConfigPath: path, AllowNoPassword: true}))
	hk := &fakeHomeKit{}
	s.SetHomeKit(hk)
	t.Cleanup(func() {
		s.SetAlertListener(nil)
		s.syncRelay()
	})
	relay.mu.Lock()
	listening := relay.listen != nil
	relay.mu.Unlock()
	if !listening || !hk.Status().On {
		t.Fatal("HomeKit on in the file, but the bridge or its alerts are off")
	}

	postHomeKit(s, "/settings/homekit", "on=1&name=Shop&port=51900")
	cfg, err := config.LoadRaw(path)
	if err != nil || cfg.HomeKit == nil || cfg.HomeKit.Name != "Shop" || cfg.HomeKit.Port != 51900 || cfg.HomeKit.Pin != "135-79-246" {
		t.Fatalf("after save: %+v %v", cfg.HomeKit, err)
	}

	w := httptest.NewRecorder()
	hk.mu.Lock()
	hk.status = homekit.Status{On: true, Name: "Shop", Code: "135-79-246", SetupURI: "X-HM://0081YCYEPAB12"}
	hk.mu.Unlock()
	s.serveHomeKitPage(w, httptest.NewRequest(http.MethodGet, "/settings/homekit", nil))
	body := w.Body.String()
	if !strings.Contains(body, "135-79-246") || !strings.Contains(body, `class="hk-qr"`) {
		t.Fatalf("the unpaired page shows no code or QR code:\n%s", body)
	}

	if postHomeKit(s, "/settings/homekit/reset", ""); hk.resets != 0 {
		t.Fatal("reset without the box ticked")
	}
	if postHomeKit(s, "/settings/homekit/reset", "sure=1"); hk.resets != 1 {
		t.Fatal("reset with the box ticked did nothing")
	}

	postHomeKit(s, "/settings/homekit", "")
	if cfg, _ := config.LoadRaw(path); cfg.HomeKit != nil {
		t.Fatal("turned off, but [homekit] is still in the file")
	}
	relay.mu.Lock()
	listening = relay.listen != nil
	relay.mu.Unlock()
	if listening || hk.Status().On {
		t.Fatal("turned off, but the bridge or its alerts are still on")
	}
	if strings.Contains(mustRead(t, path), "[homekit]") {
		t.Fatal("an empty [homekit] header was left behind")
	}
}

func mustRead(t *testing.T, path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
