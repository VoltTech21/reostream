package control

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

func panoSound(cooldown int, hours string) soundRule {
	return soundRules([]config.Camera{{Name: "pano", SoundFollows: "yard",
		SoundZones: []string{"driveway"}, SoundCooldown: cooldown, SoundHours: hours}})[0]
}

func TestSoundRuleDefaults(t *testing.T) {
	r := soundRules([]config.Camera{{Name: "pano", SoundFollows: "yard"}})[0]
	if r.Camera != "pano" || r.Frigate != "yard" || len(r.Labels) != 1 || r.Labels[0] != "person" || r.Cooldown != time.Minute {
		t.Fatalf("defaults %+v", r)
	}
	if len(soundRules([]config.Camera{{Name: "pano", SoundFollows: "x", SoundControl: "camera"}})) != 0 {
		t.Fatal("a paused sound rule runs")
	}
}

func TestSoundOncePerPersonThenCooldown(t *testing.T) {
	f := newSoundFollower(panoSound(0, ""), nil)
	t0 := time.Date(2026, 12, 8, 20, 0, 0, 0, time.Local)
	if _, play := f.event(msg("new", obj("a", "person")), t0); play {
		t.Fatal("played for a person outside the zone")
	}
	why, play := f.event(msg("update", obj("a", "person", "driveway")), t0.Add(time.Second))
	if !play || why != "person in driveway" {
		t.Fatalf("first match: %q %v", why, play)
	}
	if _, play := f.event(msg("update", obj("a", "person", "driveway")), t0.Add(5*time.Minute)); play {
		t.Fatal("played twice for the same person")
	}
	if _, play := f.event(msg("new", obj("b", "person", "driveway")), t0.Add(30*time.Second)); play {
		t.Fatal("played inside the cooldown")
	}
	if _, play := f.event(msg("new", obj("c", "person", "driveway")), t0.Add(2*time.Minute)); !play {
		t.Fatal("a new person after the cooldown did not play")
	}
	car := obj("v", "car", "driveway")
	if _, play := f.event(msg("new", car), t0.Add(10*time.Minute)); play {
		t.Fatal("played for a car")
	}
}

func TestSoundDarkAndHours(t *testing.T) {
	night := false
	f := newSoundFollower(panoSound(0, "dark"), func() bool { return night })
	t0 := time.Now()
	if _, play := f.event(msg("new", obj("a", "person", "driveway")), t0); play {
		t.Fatal("played by day")
	}
	night = true
	// The same person, now that it is dark, was already answered by day.
	if _, play := f.event(msg("update", obj("a", "person", "driveway")), t0.Add(time.Second)); play {
		t.Fatal("played for a person seen before dark")
	}
	if _, play := f.event(msg("new", obj("b", "person", "driveway")), t0.Add(2*time.Second)); !play {
		t.Fatal("did not play at night")
	}
	g := newSoundFollower(panoSound(0, "17:00-07:00"), nil)
	if _, play := g.event(msg("new", obj("a", "person", "driveway")), time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)); play {
		t.Fatal("played outside sound_hours")
	}
}

func TestSoundEndForgetsThePerson(t *testing.T) {
	f := newSoundFollower(panoSound(1, ""), nil)
	t0 := time.Now()
	f.event(msg("new", obj("a", "person", "driveway")), t0)
	f.event(msg("end", obj("a", "person", "driveway")), t0.Add(time.Second))
	if len(f.seen) != 0 {
		t.Fatal("end left the person remembered")
	}
}

func TestClipUploadKeepsTheSamples(t *testing.T) {
	path := writeTestConfig(t, "cam1")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	post := func(body []byte) map[string]any {
		resp, err := http.Post(ts.URL+"/cameras/cam1/clip", "application/octet-stream", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var j map[string]any
		json.NewDecoder(resp.Body).Decode(&j)
		return j
	}
	pcm := make([]byte, 2*clipRate) // one second
	pcm[0], pcm[1] = 0x34, 0x12
	if j := post(pcm); j["ok"] != true || !strings.Contains(j["detail"].(string), "1.0 seconds") {
		t.Fatalf("upload: %v", j)
	}
	got, err := readClip(filepath.Join(filepath.Dir(path), "sounds", "cam1.pcm"))
	if err != nil || len(got) != clipRate || got[0] != 0x1234 {
		t.Fatalf("saved clip: %d samples, first %x, %v", len(got), got[0], err)
	}
	if j := post(make([]byte, 2*clipRate*31)); j["ok"] != false {
		t.Fatalf("a 31 second clip was taken: %v", j)
	}
	if j := post([]byte{1, 2, 3}); j["ok"] != false {
		t.Fatalf("an odd byte count was taken: %v", j)
	}
}

func TestSoundControlWritesTheRule(t *testing.T) {
	t.Setenv("CAM_PW", "not-written-back")
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "listen = \"127.0.0.1:0\"\n\n[control]\nlisten = \"127.0.0.1:0\"\nallow_no_password = true\n\n[events]\nmqtt = \"127.0.0.1:1\"\n\n" +
		"[[camera]]\nname = \"pano\"\naddress = \"127.0.0.1\"\nusername = \"admin\"\npassword = \"$CAM_PW\"\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	resp := postForm(t, flashBrowser(t), ts.URL+"/cameras/pano/sound/control", url.Values{
		"by": {"frigate"}, "frigate_camera": {"yard"}, "cooldown": {"120"}, "when": {"dark"},
		// The checkbox form: only the chosen camera's boxes count.
		"picker": {"1"}, "zones.yard": {"driveway"}, "zones.fisheye": {"back_door"}, "labels.fisheye": {"car"}})
	banner := takenFlash(t, s, resp)
	// No camera answers here, so the siren half is reported, not hidden.
	if !strings.Contains(banner.Message, "saved clip") || !strings.Contains(banner.Message, "not confirmed") {
		t.Fatalf("banner %+v", banner)
	}
	cam := rawCamera(t, path, "pano")
	if !cam.FrigateSound() || cam.SoundFollows != "yard" || cam.SoundCooldown != 120 || cam.SoundHours != "dark" || cam.Password != "$CAM_PW" {
		t.Fatalf("config %+v", cam)
	}
	resp = postForm(t, flashBrowser(t), ts.URL+"/cameras/pano/sound/control", url.Values{"by": {"camera"}})
	takenFlash(t, s, resp)
	cam = rawCamera(t, path, "pano")
	if cam.FrigateSound() || cam.SoundControl != "camera" || cam.SoundFollows != "yard" {
		t.Fatalf("paused config %+v", cam)
	}
}

func TestCameraFormKeepsSoundFollows(t *testing.T) {
	cam := config.Camera{Name: "pano", Address: "192.0.2.12", Username: "admin", Password: "pw", Streams: []string{"main"},
		SoundFollows: "yard", SoundZones: []string{"porch"}, SoundCooldown: 90, SoundHours: "dark", SoundControl: "camera"}
	text := "[events]\nmqtt = \"127.0.0.1:1883\"\n\n" + cameraBlockText(cam)
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	got := cfg.Cameras[0]
	if got.SoundFollows != "yard" || len(got.SoundZones) != 1 || got.SoundCooldown != 90 || got.SoundHours != "dark" || got.SoundControl != "camera" {
		t.Fatalf("round trip: %+v", got)
	}
}
