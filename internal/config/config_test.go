package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsUnknownKeys(t *testing.T) {
	// A typo in a camera name should fail loudly at boot, not serve 404s at
	// three in the morning.
	_, err := Load("testdata/unknown_key.toml")
	if err == nil {
		t.Fatal("expected an error for an unknown key")
	}
	if !strings.Contains(err.Error(), "adress") {
		t.Fatalf("error should name the offending key, got: %v", err)
	}
}

func TestPasswordCanComeFromTheEnvironment(t *testing.T) {
	t.Setenv("TEST_CAM_PASSWORD", "s3cret")
	c, err := Load("testdata/valid.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Cameras[0].Password; got != "s3cret" {
		t.Fatalf("password = %q, want it resolved from the environment", got)
	}
}

func TestMissingEnvironmentPasswordIsAnError(t *testing.T) {
	// Failing at boot is better than a camera that silently never connects.
	os.Unsetenv("TEST_CAM_PASSWORD")
	if _, err := Load("testdata/valid.toml"); err == nil {
		t.Fatal("expected an error when the referenced variable is unset")
	}
}

func TestLoadRawLeavesAnEnvironmentReferenceUnresolved(t *testing.T) {
	// LoadRaw must not need the referenced variable set at all, and must
	// not resolve it even when it is.
	t.Setenv("TEST_CAM_PASSWORD", "s3cret")
	c, err := LoadRaw("testdata/valid.toml")
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Cameras[0].Password; got != "$TEST_CAM_PASSWORD" {
		t.Fatalf("password = %q, want the raw \"$TEST_CAM_PASSWORD\" reference untouched", got)
	}
}

func TestLoadRawStillRejectsUnknownKeys(t *testing.T) {
	_, err := LoadRaw("testdata/unknown_key.toml")
	if err == nil {
		t.Fatal("expected an error for an unknown key")
	}
	if !strings.Contains(err.Error(), "adress") {
		t.Fatalf("error should name the offending key, got: %v", err)
	}
}

func TestDuplicateStreamIsRejected(t *testing.T) {
	// A camera permits one connection per stream. Two entries for the same
	// camera and stream would have them fight, and the loser blocks the winner
	// until the camera times the session out.
	cfg := &Config{Cameras: []Camera{{Name: "a", Address: "192.0.2.1", Streams: []string{"main", "main"}}}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected duplicate stream to be rejected")
	}
}

func TestDuplicateNameIsRejected(t *testing.T) {
	cfg := &Config{Cameras: []Camera{
		{Name: "a", Address: "192.0.2.1", Streams: []string{"main"}},
		{Name: "a", Address: "192.0.2.2", Streams: []string{"main"}},
	}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected duplicate camera name to be rejected")
	}
}

func TestTwoCamerasSharingAnAddressOnAnOverlappingStreamAreRejected(t *testing.T) {
	// Different names, same physical camera, both asking for main: two
	// runners would fight for the same connection, exactly the fault this
	// daemon exists to prevent (a camera permits one connection per
	// stream, and the loser sits locked out for minutes).
	cfg := &Config{Cameras: []Camera{
		{Name: "front", Address: "192.0.2.1", Streams: []string{"main", "sub"}},
		{Name: "front-again", Address: "192.0.2.1", Streams: []string{"main"}},
	}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected two cameras sharing an address and a stream to be rejected")
	}
}

func TestTwoCamerasSharingAnAddressOnDisjointStreamsAreAllowed(t *testing.T) {
	// Safe on purpose: a real camera's main, sub and extern are already
	// independent Baichuan connections (see the supervisor package), so
	// splitting them across two config entries with different names is no
	// different from one entry listing all three. There is nothing here to
	// fight over.
	cfg := &Config{Cameras: []Camera{
		{Name: "front-main", Address: "192.0.2.1", Streams: []string{"main"}},
		{Name: "front-sub", Address: "192.0.2.1", Streams: []string{"sub"}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected disjoint streams on a shared address to be allowed, got: %v", err)
	}
}

func TestSharedAddressCheckNormalizesThePort(t *testing.T) {
	// "192.0.2.1" and "192.0.2.1:9000" name the same camera on the wire
	// (see NormalizeAddr / baichuan.Dial's own default), so this must be
	// caught the same as an exact string match would be.
	cfg := &Config{Cameras: []Camera{
		{Name: "front", Address: "192.0.2.1", Streams: []string{"main"}},
		{Name: "front-again", Address: "192.0.2.1:9000", Streams: []string{"main"}},
	}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected the default-port form to be recognized as the same address")
	}
}

func TestUnknownStreamNameIsRejected(t *testing.T) {
	cfg := &Config{Cameras: []Camera{{Name: "a", Address: "192.0.2.1", Streams: []string{"hi-res"}}}}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an unknown stream name to be rejected")
	}
}

func TestZoomSubIsAStreamName(t *testing.T) {
	cfg := &Config{Cameras: []Camera{{Name: "a", Address: "192.0.2.1", Streams: []string{"main", "zoom", "zoom_sub"}}}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("zoom_sub rejected: %v", err)
	}
}

// A motion topic is read from the [events] broker, so it needs one.
func TestMotionTopicNeedsAnEventsBroker(t *testing.T) {
	cam := Camera{Name: "a", Address: "192.0.2.1", UID: "95270000TESTUID1", MotionTopic: "reostream/argus/motion"}
	if err := (&Config{Cameras: []Camera{cam}}).Validate(); err == nil {
		t.Fatal("motion_topic accepted with no [events] mqtt")
	}
	if err := (&Config{Cameras: []Camera{cam}, Events: &EventsConfig{MQTT: "192.0.2.5:1883"}}).Validate(); err != nil {
		t.Fatalf("motion_topic with a broker rejected: %v", err)
	}
}

func TestLoadRTSPSection(t *testing.T) {
	cfg, err := Load("testdata/rtsp.toml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.RTSP == nil {
		t.Fatal("RTSP section not decoded")
	}
	if cfg.RTSP.Listen != "0.0.0.0:8554" {
		t.Errorf("listen = %q", cfg.RTSP.Listen)
	}
	if got := cfg.Cameras[0].RTSP; len(got) != 1 || got[0] != "main" {
		t.Errorf("camera rtsp = %v, want [main]", got)
	}
}

// Absent section means RTSP is off, which is the default posture.
func TestRTSPAbsentMeansOff(t *testing.T) {
	t.Setenv("TEST_CAM_PASSWORD", "x")
	cfg, err := Load("testdata/valid.toml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if cfg.RTSP != nil {
		t.Error("RTSP should be nil when the section is absent")
	}
}

// Serving a stream the camera is not pulling would publish a URL that never
// carries a frame, which is the kind of thing found at three in the morning.
func TestRTSPStreamMustBePulled(t *testing.T) {
	cfg := Config{
		Listen: ":8560",
		RTSP:   &RTSPConfig{Listen: ":8554"},
		Cameras: []Camera{{
			Name: "a", Address: "192.0.2.1", Username: "admin",
			Streams: []string{"main"}, RTSP: []string{"sub"},
		}},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an error for an rtsp stream that is not pulled")
	}
}

// An rtsp entry with no listener configured cannot be served either.
func TestRTSPWithoutListenerIsAnError(t *testing.T) {
	cfg := Config{
		Listen: ":8560",
		Cameras: []Camera{{
			Name: "a", Address: "192.0.2.1", Username: "admin",
			Streams: []string{"main"}, RTSP: []string{"main"},
		}},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an error for rtsp with no [rtsp] section")
	}
}

func TestRTSPUnknownStreamName(t *testing.T) {
	cfg := Config{
		Listen: ":8560",
		RTSP:   &RTSPConfig{Listen: ":8554"},
		Cameras: []Camera{{
			Name: "a", Address: "192.0.2.1", Username: "admin",
			Streams: []string{"main"}, RTSP: []string{"quad"},
		}},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected an error for an unknown rtsp stream name")
	}
}

func TestControlPasswordComesFromTheEnvironment(t *testing.T) {
	t.Setenv("TEST_CONTROL_PW", "hunter2")
	cfg, err := Load("testdata/control.toml")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Control == nil {
		t.Fatal("no [control] section decoded")
	}
	if cfg.Control.Password != "hunter2" {
		t.Fatalf("password is %q, want the resolved environment value", cfg.Control.Password)
	}
}

func TestControlWithoutAPasswordIsRefused(t *testing.T) {
	cfg := Config{
		Control: &ControlConfig{Listen: "0.0.0.0:8562"},
		Cameras: []Camera{{Name: "a", Address: "x", Streams: []string{"main"}}},
	}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("a control listener with no password was accepted")
	}
	if !strings.Contains(err.Error(), "allow_no_password") {
		t.Fatalf("error %q does not say how to proceed deliberately", err)
	}
}

// Load needs [control].password to resolve too: it is what the one process
// starts its own control listener with, in addition to dialing cameras.
func TestLoadStillRequiresControlPassword(t *testing.T) {
	os.Unsetenv("TEST_DIALING_UNSET_CONTROL_PW")
	t.Setenv("TEST_DIALING_CAM_PASSWORD", "s3cret")

	if _, err := Load("testdata/dialing.toml"); err == nil {
		t.Fatal("expected Load to fail when [control].password's variable is unset")
	}
}

func TestControlWithoutAPasswordIsAllowedWhenSaidExplicitly(t *testing.T) {
	cfg := Config{
		Control: &ControlConfig{Listen: "0.0.0.0:8562", AllowNoPassword: true},
		Cameras: []Camera{{Name: "a", Address: "x", Streams: []string{"main"}}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestAConfigWithNoCamerasIsValid(t *testing.T) {
	// Correct for a daemon configured by hand, and exactly wrong for one
	// that configures itself: a fresh install has no cameras yet and must
	// still start, serve its page, and let somebody add one.
	cfg := Config{Listen: "0.0.0.0:8560"}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("an empty fleet was rejected: %v", err)
	}
}

func TestACameraWithNoStreamsIsStillRejected(t *testing.T) {
	// Zero cameras is a starting state. A camera that pulls nothing is a
	// mistake, and the distinction must survive.
	cfg := Config{
		Listen:  "0.0.0.0:8560",
		Cameras: []Camera{{Name: "a", Address: "192.0.2.10"}},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("a camera with no streams was accepted")
	}
}

// A Home Hub or NVR serves each paired camera as a channel on one address,
// so several cameras sharing an address and every stream is the normal case
// there, as long as their channels differ.
func TestHubCamerasShareAnAddressOnDifferentChannels(t *testing.T) {
	cfg := &Config{Cameras: []Camera{
		{Name: "porch", Address: "192.0.2.9", Channel: 0, Streams: []string{"main", "sub"}},
		{Name: "yard", Address: "192.0.2.9", Channel: 1, Streams: []string{"main", "sub"}},
	}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("hub cameras on separate channels rejected: %v", err)
	}
	cfg.Cameras[1].Channel = 0
	if err := cfg.Validate(); err == nil {
		t.Fatal("two cameras on the same hub channel and stream accepted")
	}
	cfg.Cameras[1].Channel = 64
	if err := cfg.Validate(); err == nil {
		t.Fatal("channel 64 accepted")
	}
}

func TestChannelLoadsFromTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[[camera]]\nname = \"yard\"\naddress = \"192.0.2.9\"\nchannel = 3\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cameras[0].Channel != 3 {
		t.Fatalf("channel = %d, want 3", cfg.Cameras[0].Channel)
	}
}

func TestUIDIsRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.toml")
	body := "[[camera]]\nname = \"porch\"\naddress = \"192.0.2.7\"\nuid = \"95270000TESTUID1\"\nstreams = [\"sub\"]\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadRaw(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Cameras[0].UID; got != "95270000TESTUID1" {
		t.Fatalf("uid = %q", got)
	}
}

// A whole camera from the environment, as a Kubernetes Secret supplies it
// (issue #4): the docs promise "$NAME" works for any value, and an address
// or username left as a literal "$NAME" is dialed as a hostname.
func TestCameraAddressAndUsernameComeFromTheEnvironment(t *testing.T) {
	t.Setenv("CAM_ADDR", "10.0.4.5")
	t.Setenv("CAM_USER", "stream")
	t.Setenv("CAM_PASS", "pw")
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[[camera]]\nname = \"backyard\"\naddress = \"$CAM_ADDR\"\nusername = \"$CAM_USER\"\npassword = \"$CAM_PASS\"\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Cameras[0]
	if c.Address != "10.0.4.5" || c.Username != "stream" || c.Password != "pw" {
		t.Fatalf("got %q %q %q", c.Address, c.Username, c.Password)
	}

	raw, err := LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Cameras[0].Address != "$CAM_ADDR" {
		t.Fatalf("LoadRaw resolved the address to %q", raw.Cameras[0].Address)
	}

	os.Unsetenv("CAM_ADDR")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "address") {
		t.Fatalf("unset address variable: %v", err)
	}
}

func TestAlwaysOnNeedsAUID(t *testing.T) {
	c := &Config{Cameras: []Camera{{Name: "a", Address: "1.1.1.1", Streams: []string{"main"}, AlwaysOn: true}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "always_on") {
		t.Fatalf("Validate = %v, want an always_on refusal", err)
	}
}

// The video outputs' login is optional, and an [rtsp] section without one
// is open exactly as before.
func TestRTSPWithoutALoginIsOpen(t *testing.T) {
	cfg, err := Load("testdata/rtsp.toml")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if _, _, ok := cfg.RTSP.Credentials(); ok {
		t.Fatal("an [rtsp] section with no username asks for a login")
	}
	var off *RTSPConfig
	if _, _, ok := off.Credentials(); ok {
		t.Fatal("no [rtsp] section at all asks for a login")
	}
}

// The login takes "$NAME" like every other secret in the file, so it can
// stay out of the file.
func TestRTSPLoginComesFromTheEnvironment(t *testing.T) {
	t.Setenv("TEST_RTSP_USER", "frigate")
	t.Setenv("TEST_RTSP_PASS", "s3cret")
	path := filepath.Join(t.TempDir(), "c.toml")
	text := "[rtsp]\nlisten = \":8561\"\nusername = \"$TEST_RTSP_USER\"\npassword = \"$TEST_RTSP_PASS\"\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	user, pass, ok := cfg.RTSP.Credentials()
	if !ok || user != "frigate" || pass != "s3cret" {
		t.Fatalf("credentials = %q, %q, %v; want the environment's values", user, pass, ok)
	}

	os.Unsetenv("TEST_RTSP_PASS")
	if _, err := Load(path); err == nil {
		t.Fatal("an unset $NAME for the rtsp password was accepted")
	}
}

// Half a login is refused rather than read as one: a password with no
// username would look protected in the file and be open on the wire.
func TestRTSPLoginNeedsBothHalves(t *testing.T) {
	for _, r := range []RTSPConfig{
		{Listen: ":8561", Password: "x"},
		{Listen: ":8561", Username: "x"},
		{Listen: ":8561", Username: "a:b", Password: "x"},
	} {
		cfg := Config{RTSP: &r}
		if err := cfg.Validate(); err == nil {
			t.Errorf("username %q, password %q was accepted", r.Username, r.Password)
		}
	}
	cfg := Config{RTSP: &RTSPConfig{Listen: ":8561", Username: "frigate", Password: "x"}}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a whole login was refused: %v", err)
	}
}

// A tester kept the broker password out of the file the way the camera
// passwords are, and the broker answered "not authorised" with nothing to
// say why.
func TestMQTTLoginCanComeFromTheEnvironment(t *testing.T) {
	t.Setenv("TEST_CAM_PASSWORD", "s3cret")
	t.Setenv("TEST_MQTT_PASSWORD", "brokerpw")
	p := filepath.Join(t.TempDir(), "c.toml")
	raw, err := os.ReadFile("testdata/valid.toml")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[events]\nmqtt = \"127.0.0.1:1883\"\nmqtt_user = \"reostream\"\nmqtt_password = \"$TEST_MQTT_PASSWORD\"\n")...)
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := c.Events.MQTTPassword; got != "brokerpw" {
		t.Fatalf("mqtt_password = %q, want it resolved from the environment", got)
	}
}

func TestTalkGainIsMinusTwelveToTwelveInStepsOfThree(t *testing.T) {
	for g, ok := range map[int]bool{0: true, -12: true, 12: true, 9: true, -3: true, 5: false, 15: false, -15: false} {
		c := Config{Cameras: []Camera{{Name: "a", Address: "192.0.2.1", Streams: []string{"main"}, TalkGainDB: g}}}
		if err := c.Validate(); (err == nil) != ok {
			t.Errorf("talk_gain_db %d: %v", g, err)
		}
	}
}

// #43: a battery camera behind a Home Hub has no UID; battery = true is
// what lets it sleep, and with it streams may be left out.
func TestBatteryCameraBehindAHub(t *testing.T) {
	cam := Camera{Name: "doorbell", Address: "192.0.2.20", Channel: 1, Battery: true}
	if !cam.Sleeps() {
		t.Fatal("battery = true does not sleep")
	}
	c := &Config{Cameras: []Camera{cam}}
	if err := c.Validate(); err != nil {
		t.Fatalf("a hub battery camera with no streams: %v", err)
	}
	cam.AlwaysOn, cam.WakeOnRTSP = true, true
	c = &Config{Cameras: []Camera{cam}}
	if err := c.Validate(); err != nil {
		t.Fatalf("always_on and wake_on_rtsp on a hub battery camera: %v", err)
	}
}

func TestWakeOnRTSPNeedsABatteryCamera(t *testing.T) {
	c := &Config{Cameras: []Camera{{Name: "a", Address: "1.1.1.1", Streams: []string{"main"}, WakeOnRTSP: true}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "wake_on_rtsp") {
		t.Fatalf("Validate = %v, want a wake_on_rtsp refusal", err)
	}
}

func TestBatteryAndWakeOnRTSPLoadFromTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(path, []byte("listen = \"0.0.0.0:8560\"\n[[camera]]\nname = \"d\"\naddress = \"192.0.2.20\"\nchannel = 1\nbattery = true\nwake_on_rtsp = true\n"), 0o600)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c := cfg.Cameras[0]; !c.Battery || !c.WakeOnRTSP {
		t.Fatalf("loaded %+v", c)
	}
}

// #48: motion_wake defaults on, loads off from the file, and is only for a
// battery camera.
func TestMotionWake(t *testing.T) {
	if !(Camera{UID: "x"}).WakesForMotion() {
		t.Fatal("motion_wake left out is not on")
	}
	path := filepath.Join(t.TempDir(), "c.toml")
	os.WriteFile(path, []byte("listen = \"0.0.0.0:8560\"\n[[camera]]\nname = \"d\"\naddress = \"192.0.2.20\"\nuid = \"95270000TESTUID1\"\nmotion_wake = false\n"), 0o600)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cameras[0].WakesForMotion() {
		t.Fatal("motion_wake = false loaded as on")
	}
	off := false
	c := &Config{Cameras: []Camera{{Name: "a", Address: "1.1.1.1", Streams: []string{"main"}, MotionWake: &off}}}
	if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "motion_wake") {
		t.Fatalf("Validate = %v, want a motion_wake refusal", err)
	}
}

func TestLightFollowsValidation(t *testing.T) {
	const mq = "[events]\nmqtt = \"127.0.0.1:1883\"\n\n"
	cam := "[[camera]]\nname = \"pano\"\naddress = \"192.0.2.12\"\npassword = \"pw\"\nstreams = [\"main\"]\n"
	for _, c := range []struct {
		name, text, want string
	}{
		{"ok", mq + cam + "light_follows = \"yard\"\nlight_zones = [\"porch\"]\nlight_hold = 90\nlight_hours = \"17:00-07:00\"\n", ""},
		{"no broker", cam + "light_follows = \"yard\"\n", "needs an [events] section"},
		{"orphan field", mq + cam + "light_zones = [\"porch\"]\n", "need light_follows"},
		{"hold", mq + cam + "light_follows = \"p\"\nlight_hold = 4000\n", "light_hold"},
		{"dark", mq + cam + "light_follows = \"yard\"\nlight_hours = \"dark\"\n", ""},
		{"paused", mq + cam + "light_follows = \"yard\"\nlight_control = \"camera\"\n", ""},
		{"paused without broker", cam + "light_follows = \"yard\"\nlight_control = \"camera\"\n", ""},
		{"control word", mq + cam + "light_follows = \"p\"\nlight_control = \"reolink\"\n", "light_control"},
		{"frigate without rule", mq + cam + "light_control = \"frigate\"\n", "needs light_follows"},
		{"sound ok", mq + cam + "sound_follows = \"yard\"\nsound_hours = \"dark\"\nsound_cooldown = 90\n", ""},
		{"sound no broker", cam + "sound_follows = \"yard\"\n", "needs an [events] section"},
		{"sound orphan", mq + cam + "sound_zones = [\"porch\"]\n", "need sound_follows"},
		{"sound cooldown", mq + cam + "sound_follows = \"p\"\nsound_cooldown = -1\n", "sound_cooldown"},
		{"sound hours", mq + cam + "sound_follows = \"p\"\nsound_hours = \"dusk\"\n", "sound_hours"},
		{"hours shape", mq + cam + "light_follows = \"p\"\nlight_hours = \"dusk-dawn\"\n", "light_hours"},
		{"hours range", mq + cam + "light_follows = \"p\"\nlight_hours = \"25:00-07:00\"\n", "light_hours"},
		{"hours empty span", mq + cam + "light_follows = \"p\"\nlight_hours = \"07:00-07:00\"\n", "same time"},
		{"battery", mq + cam + "uid = \"95270000ABCDEFGH\"\nlight_follows = \"p\"\n", "wired camera"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "c.toml")
			if err := os.WriteFile(p, []byte(c.text), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(p)
			switch {
			case c.want == "" && err != nil:
				t.Fatalf("refused: %v", err)
			case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
				t.Fatalf("err = %v, want it to mention %q", err, c.want)
			}
		})
	}
}

func TestParseHours(t *testing.T) {
	from, to, err := ParseHours("17:00 - 07:30")
	if err != nil || from != 17*60 || to != 7*60+30 {
		t.Fatalf("got %d %d %v", from, to, err)
	}
	for _, bad := range []string{"", "17:00", "7-8", "17:60-01:00", "aa:bb-cc:dd"} {
		if _, _, err := ParseHours(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// #80: a value that really starts with "$" is written "$$...", and every
// field that takes "$NAME" reads the escape the same way.
func TestDoubleDollarIsALiteralDollar(t *testing.T) {
	t.Setenv("PASS", "from-env")
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(`listen = "127.0.0.1:0"

[rtsp]
username = "$$user"
password = "$PASS"

[events]
mqtt = "127.0.0.1:1883"
mqtt_user = "$$mq"
mqtt_password = "$$$PASS"

[control]
listen = "127.0.0.1:0"
password = "$$control-password"

[[camera]]
name = "a"
address = "192.0.2.1"
username = "admin"
password = "$$abc"
streams = ["main"]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string][2]string{
		"camera password": {c.Cameras[0].Password, "$abc"},
		"rtsp username":   {c.RTSP.Username, "$user"},
		"rtsp password":   {c.RTSP.Password, "from-env"},
		"mqtt user":       {c.Events.MQTTUser, "$mq"},
		"mqtt password":   {c.Events.MQTTPassword, "$$PASS"},
		"control":         {c.Control.Password, "$control-password"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s = %q, want %q", name, got[0], got[1])
		}
	}
	raw, err := LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	if raw.Cameras[0].Password != "$$abc" {
		t.Errorf("LoadRaw must keep the escape as written, got %q", raw.Cameras[0].Password)
	}
}

func TestEnvRefAndLiteral(t *testing.T) {
	for _, c := range []struct {
		in, name, lit string
		ref           bool
	}{
		{"$NAME", "NAME", "", true},
		{"$$abc", "", "$abc", false},
		{"plain", "", "plain", false},
		{"$", "", "", true},
		{"$$", "", "$", false},
	} {
		name, ref := EnvRef(c.in)
		if ref != c.ref || name != c.name {
			t.Errorf("EnvRef(%q) = %q, %v", c.in, name, ref)
		}
		if !ref && Literal(c.in) != c.lit {
			t.Errorf("Literal(%q) = %q, want %q", c.in, Literal(c.in), c.lit)
		}
	}
}
