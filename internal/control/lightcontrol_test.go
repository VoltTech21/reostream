package control

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/cgi"
	"github.com/VoltTech21/reostream/internal/config"
)

// The switch moves both halves together: the config lines and the
// camera's own trigger, off for Frigate and back to motion for the camera.
func TestLightControlSwitchesBothHalves(t *testing.T) {
	old := floodlightSettle
	floodlightSettle = 300 * time.Millisecond
	t.Cleanup(func() { floodlightSettle = old })

	var mu sync.Mutex
	mode, state := 1, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch cmd := r.URL.Query().Get("cmd"); cmd {
		case "Login":
			w.Write([]byte(loginReply("tok")))
		case "Logout":
			w.Write([]byte(`[{"cmd":"Logout","code":0,"value":{"rspCode":200}}]`))
		case "GetWhiteLed":
			w.Write([]byte(`[{"cmd":"GetWhiteLed","code":0,"value":{"WhiteLed":{"mode":` + strconv.Itoa(mode) + `,"state":` + strconv.Itoa(state) + `,"bright":93}}}]`))
		case "SetWhiteLed":
			b, _ := io.ReadAll(r.Body)
			body := string(b)
			mode, state = 1, 0
			if strings.Contains(body, `"mode":0`) {
				mode = 0
			}
			if !strings.Contains(body, `"bright":93`) {
				t.Errorf("SetWhiteLed dropped the camera's other fields: %s", body)
			}
			w.Write([]byte(`[{"cmd":"SetWhiteLed","code":0}]`))
		default:
			t.Errorf("unexpected cmd %q", cmd)
		}
	}))
	t.Cleanup(srv.Close)
	cgiDial := func(Camera) (*cgi.Client, error) {
		return cgi.Dial(strings.TrimPrefix(srv.URL, "http://"), "admin", "")
	}
	// A "$NAME" password, as the real config has: the switch must write
	// the reference back, not the secret behind it.
	t.Setenv("CAM_PW", "not-written-back")
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "listen = \"127.0.0.1:0\"\n\n[control]\nlisten = \"127.0.0.1:0\"\nallow_no_password = true\n\n[events]\nmqtt = \"127.0.0.1:1\"\n\n" +
		"[[camera]]\nname = \"pano\"\naddress = \"192.0.2.12\"\nusername = \"admin\"\npassword = \"$CAM_PW\"\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path, CGIDial: cgiDial})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp := postForm(t, flashBrowser(t), ts.URL+"/cameras/pano/floodlight/control", url.Values{
		"by": {"frigate"}, "frigate_camera": {"yard"}, "zones": {"driveway, porch"}, "hold": {""}, "when": {"dark"},
		"labels": {"car", "person", "motion"}})
	if resp.StatusCode != http.StatusSeeOther {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("status %d: %s", resp.StatusCode, b)
	}
	banner := takenFlash(t, s, resp)
	if banner.Outcome != "confirmed" || !strings.Contains(banner.Message, "driven by Frigate") {
		t.Fatalf("to frigate: %+v", banner)
	}
	cam := rawCamera(t, path, "pano")
	if !cam.FrigateLights() || cam.LightFollows != "yard" || len(cam.LightZones) != 2 || cam.LightHours != "dark" || cam.Password != "$CAM_PW" ||
		!slices.Equal(cam.LightLabels, []string{"car", "person", "motion"}) {
		t.Fatalf("config after frigate: %+v", cam)
	}
	mu.Lock()
	if mode != 0 {
		t.Errorf("camera's own trigger mode %d, want 0", mode)
	}
	mu.Unlock()

	resp = postForm(t, flashBrowser(t), ts.URL+"/cameras/pano/floodlight/control", url.Values{"by": {"camera"}})
	banner = takenFlash(t, s, resp)
	if banner.Outcome != "confirmed" || !strings.Contains(banner.Message, "own trigger") {
		t.Fatalf("to camera: %+v", banner)
	}
	cam = rawCamera(t, path, "pano")
	if cam.FrigateLights() || cam.LightControl != "camera" || cam.LightFollows != "yard" || len(cam.LightZones) != 2 || len(cam.LightLabels) != 3 {
		t.Fatalf("config after camera should keep the rule, paused: %+v", cam)
	}
	if len(lightRules([]config.Camera{cam})) != 0 {
		t.Fatal("a paused rule still runs")
	}
	mu.Lock()
	if mode != 1 || state != 0 {
		t.Errorf("camera's own trigger %d/%d, want motion 1/0", mode, state)
	}
	mu.Unlock()
}

func TestLightControlRefusesWithoutABroker(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"),
		CGIDial: func(Camera) (*cgi.Client, error) {
			t.Error("the camera was touched for a refused switch")
			return nil, nil
		}})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	resp := postForm(t, flashBrowser(t), ts.URL+"/cameras/cam1/floodlight/control", url.Values{"by": {"frigate"}, "frigate_camera": {"x"}})
	if b := takenFlash(t, s, resp); b.Outcome != "refused" || !strings.Contains(b.Message, "mqtt") {
		t.Fatalf("banner %+v", b)
	}
}

func rawCamera(t *testing.T, path, name string) config.Camera {
	t.Helper()
	cfg, err := config.LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	cam, ok := cameraNamed(cfg, name)
	if !ok {
		t.Fatalf("%s gone from the config", name)
	}
	return cam
}
