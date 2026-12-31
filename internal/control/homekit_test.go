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
	switch {
	case strings.HasSuffix(path, "/reset"):
		s.serveHomeKitReset(w, req)
	case strings.HasSuffix(path, "/cameras"):
		s.saveHomeKitCameras(w, req)
	default:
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
	s.relay.mu.Lock()
	listening := s.relay.listen != nil
	s.relay.mu.Unlock()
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
	s.relay.mu.Lock()
	listening = s.relay.listen != nil
	s.relay.mu.Unlock()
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

// The live view list sets homekit_main per camera: ticked on, unticked
// off, and a camera the form did not show is left as it is.
func TestTheHomeKitPageSetsMainStreamPerCamera(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cams := ""
	for i, n := range []string{"door", "yard", "shed"} {
		cams += "\n[[camera]]\nname = \"" + n + "\"\naddress = \"192.0.2." + string(rune('1'+i)) + "\"\nusername = \"admin\"\nstreams = [\"main\", \"sub\"]\n"
	}
	cams += "homekit_main = true\n" // shed
	os.WriteFile(path, []byte("listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n\n[homekit]\n"+cams), 0o600)
	s := newTestServer(t, noCamera(Options{ConfigPath: path, AllowNoPassword: true}))
	hk := &fakeHomeKit{}
	s.SetHomeKit(hk)
	t.Cleanup(func() {
		s.SetAlertListener(nil)
		s.syncRelay()
	})

	w := httptest.NewRecorder()
	s.serveHomeKitPage(w, httptest.NewRequest(http.MethodGet, "/settings/homekit", nil))
	if body := w.Body.String(); !strings.Contains(body, `name="main" value="shed" checked`) || strings.Contains(body, `name="main" value="door" checked`) {
		t.Fatalf("the list does not show homekit_main:\n%s", body)
	}

	postHomeKit(s, "/settings/homekit/cameras", "cam=door&cam=yard&main=door")
	cfg, err := config.LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range cfg.Cameras {
		got[c.Name] = c.HomeKitMain
	}
	if !got["door"] || got["yard"] || !got["shed"] {
		t.Fatalf("after save: %v", got)
	}
	postHomeKit(s, "/settings/homekit/cameras", "cam=door&cam=shed")
	cfg, _ = config.LoadRaw(path)
	for _, c := range cfg.Cameras {
		if c.HomeKitMain {
			t.Fatalf("%s still has homekit_main after unticking", c.Name)
		}
	}
}

// D#75: the page leaves a camera out of the Home app with homekit_off, and
// keeps its main stream choice; a form with no show boxes changes neither.
func TestTheHomeKitPageLeavesACameraOut(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cams := ""
	for i, n := range []string{"door", "yard"} {
		cams += "\n[[camera]]\nname = \"" + n + "\"\naddress = \"192.0.2." + string(rune('1'+i)) + "\"\nusername = \"admin\"\nstreams = [\"main\", \"sub\"]\n"
	}
	cams += "homekit_main = true\n" // yard
	os.WriteFile(path, []byte("listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n\n[homekit]\n"+cams), 0o600)
	s := newTestServer(t, noCamera(Options{ConfigPath: path, AllowNoPassword: true}))
	s.SetHomeKit(&fakeHomeKit{})
	t.Cleanup(func() {
		s.SetAlertListener(nil)
		s.syncRelay()
	})
	off := func() map[string][2]bool {
		cfg, err := config.LoadRaw(path)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string][2]bool{}
		for _, c := range cfg.Cameras {
			m[c.Name] = [2]bool{c.HomeKitOff, c.HomeKitMain}
		}
		return m
	}

	postHomeKit(s, "/settings/homekit/cameras", "shows=1&cam=door&cam=yard&show=door&main=yard")
	if got := off(); got["door"] != [2]bool{false, false} || got["yard"] != [2]bool{true, true} {
		t.Fatalf("after hiding yard: %v (want yard off, keeping main)", got)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "homekit_off = true") {
		t.Fatalf("config does not say homekit_off:\n%s", b)
	}
	w := httptest.NewRecorder()
	s.serveHomeKitPage(w, httptest.NewRequest(http.MethodGet, "/settings/homekit", nil))
	if body := w.Body.String(); !strings.Contains(body, `name="show" value="door" checked`) || strings.Contains(body, `name="show" value="yard" checked`) {
		t.Fatalf("the list does not show which cameras are in:\n%s", body)
	}

	postHomeKit(s, "/settings/homekit/cameras", "cam=door&cam=yard&main=yard")
	if got := off(); !got["yard"][0] {
		t.Fatalf("a form without show boxes brought yard back: %v", got)
	}
	postHomeKit(s, "/settings/homekit/cameras", "shows=1&cam=door&cam=yard&show=door&show=yard&main=yard")
	if got := off(); got["yard"] != [2]bool{false, true} {
		t.Fatalf("after showing yard again: %v", got)
	}
}
