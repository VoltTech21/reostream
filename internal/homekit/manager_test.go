package homekit

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// The QR payload carries the code, the bridge category and the IP flag in
// nine base 36 digits, then the setup id.
func TestSetupURIPacksTheCodeCategoryAndFlag(t *testing.T) {
	uri := setupURI("13579246", "AB12")
	if !strings.HasPrefix(uri, "X-HM://") || !strings.HasSuffix(uri, "AB12") || len(uri) != len("X-HM://")+9+4 {
		t.Fatalf("%q", uri)
	}
	n, err := strconv.ParseUint(uri[7:16], 36, 64)
	if err != nil {
		t.Fatal(err)
	}
	if code := n & (1<<27 - 1); code != 13579246 {
		t.Errorf("code %d", code)
	}
	if flags := n >> 27 & 0xf; flags != 2 {
		t.Errorf("flags %d, want 2 (IP)", flags)
	}
	if cat := n >> 31 & 0xff; cat != 2 {
		t.Errorf("category %d, want 2 (bridge)", cat)
	}
	if ver := n >> 43; ver != 0 {
		t.Errorf("version %d", ver)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// The bridge follows the config: on, rebuilt for a new camera, reset to a
// new identity with the code kept, and off.
func TestTheManagerFollowsTheConfig(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerOptions{Dir: dir})
	defer m.Stop()
	port := freePort(t)
	cfg := &config.Config{
		HomeKit: &config.HomeKitConfig{Name: "manager test", Port: port},
		Cameras: []config.Camera{{Name: "door", Streams: []string{"main", "sub"}}},
	}
	if err := m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	st := m.Status()
	if !st.On || st.Port != port || len(st.Cameras) != 1 || st.Paired || !strings.HasPrefix(st.SetupURI, "X-HM://") {
		t.Fatalf("on: %+v", st)
	}
	first := m.bridge
	if m.Apply(cfg); m.bridge != first {
		t.Fatal("the same config built the bridge again")
	}
	cfg2 := *cfg
	cfg2.Cameras = append(cfg2.Cameras, config.Camera{Name: "yard", Streams: []string{"main"}})
	if err := m.Apply(&cfg2); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st.Cameras) != 2 {
		t.Fatalf("after adding a camera: %+v", st)
	}

	code := m.Status().Code
	uuid, _ := os.ReadFile(filepath.Join(dir, "uuid"))
	os.WriteFile(filepath.Join(dir, "phone.pairing"), []byte("x"), 0o600)
	if err := m.Reset(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "phone.pairing")); !os.IsNotExist(err) {
		t.Fatal("a pairing survived the reset")
	}
	if again, _ := os.ReadFile(filepath.Join(dir, "uuid")); len(uuid) > 0 && string(again) == string(uuid) {
		t.Fatal("the bridge kept its identity")
	}
	if st := m.Status(); !st.On || st.Code != code {
		t.Fatalf("after reset: %+v, code was %s", st, code)
	}

	if err := m.Apply(&config.Config{Cameras: cfg.Cameras}); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); st.On {
		t.Fatalf("off: %+v", st)
	}
	l, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		t.Fatalf("the port is still held after off: %v", err)
	}
	l.Close()
}

// Only a camera whose motion can reach reostream gets a sensor: a wired
// camera, on its own or behind an NVR (the recorder's alert connection
// carries it), or one with a motion_topic. A battery camera behind a hub
// without one does not.
func TestReportsMotion(t *testing.T) {
	for _, tc := range []struct {
		c    config.Camera
		want bool
	}{
		{config.Camera{Name: "own"}, true},
		{config.Camera{Name: "nvr", Channel: 3}, true},
		{config.Camera{Name: "hub_battery", Channel: 1, Battery: true}, false},
		{config.Camera{Name: "hub_topic", Channel: 1, Battery: true, MotionTopic: "frigate/hub/motion"}, true},
	} {
		if got := reportsMotion(tc.c); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.c.Name, got, tc.want)
		}
	}
}

// A camera's first doorbell press makes it a doorbell: the bridge is built
// again with a Doorbell service on it, and that is kept for the next start
// and through a reset.
func TestAFirstDoorbellPressMakesADoorbell(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(ManagerOptions{Dir: dir})
	defer m.Stop()
	cfg := &config.Config{
		HomeKit: &config.HomeKitConfig{Port: freePort(t)},
		Cameras: []config.Camera{{Name: "door", Streams: []string{"sub"}}, {Name: "yard", Streams: []string{"sub"}}},
	}
	if err := m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	if b := m.bridge; b.bells["door"] != nil {
		t.Fatal("a doorbell before any press")
	}
	m.Alert("door", "visitor", true)
	m.Alert("garden", "visitor", true) // not on the bridge: ignored
	deadline := time.Now().Add(5 * time.Second)
	for {
		m.mu.Lock()
		b := m.bridge
		m.mu.Unlock()
		if b != nil && b.bells["door"] != nil {
			if b.bells["yard"] != nil {
				t.Fatal("the other camera became a doorbell too")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bridge was not built again with a doorbell")
		}
		time.Sleep(50 * time.Millisecond)
	}
	m.Alert("door", "visitor", true) // rung, not learned again
	if got := loadDoorbells(dir); !got["door"] || got["garden"] {
		t.Fatalf("doorbells kept: %v", got)
	}
	if err := m.Reset(); err != nil {
		t.Fatal(err)
	}
	if !loadDoorbells(dir)["door"] {
		t.Fatal("a reset forgot the doorbell")
	}
}

// A camera that says it has no speaker has the bridge built again without
// the Home app's talk button on it, and that is kept for the next start
// (#67).
func TestACameraWithNoSpeakerLosesTheTalkButton(t *testing.T) {
	old := speakerSettle
	speakerSettle = 50 * time.Millisecond
	defer func() { speakerSettle = old }()
	dir := t.TempDir()
	talk := func(context.Context, string) (TalkSession, error) { return nil, errors.New("no") }
	m := NewManager(ManagerOptions{Dir: dir, Talk: talk})
	defer m.Stop()
	cfg := &config.Config{
		HomeKit: &config.HomeKitConfig{Port: freePort(t)},
		Cameras: []config.Camera{{Name: "door", Streams: []string{"sub"}}, {Name: "yard", Streams: []string{"sub"}}},
	}
	if err := m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	first := m.bridge
	m.mu.Unlock()
	if c, _ := first.camera("yard"); c.NoSpeaker {
		t.Fatal("no talk button before the camera answered")
	}
	m.Speaker("door", true)
	m.Speaker("yard", false)
	m.Speaker("yard", false)
	deadline := time.Now().Add(5 * time.Second)
	var b *Bridge
	for {
		m.mu.Lock()
		b = m.bridge
		m.mu.Unlock()
		if b != nil && b != first {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the bridge was not built again")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c, _ := b.camera("yard"); !c.NoSpeaker {
		t.Fatal("the camera with no speaker kept its talk button")
	}
	if c, _ := b.camera("door"); c.NoSpeaker {
		t.Fatal("the camera with a speaker lost its talk button")
	}

	m2 := NewManager(ManagerOptions{Dir: dir, Talk: talk})
	m2.loadSpeakers()
	if has, ok := m2.speakers["yard"]; !ok || has {
		t.Fatalf("speakers kept: %v", m2.speakers)
	}
}

// homekit_main puts the main stream first, and a change of it is a change
// the bridge rebuilds for.
func TestHomeKitMainPutsTheMainStreamFirst(t *testing.T) {
	c := config.Camera{Name: "door", Streams: []string{"main", "sub"}}
	if got := liveStreams(c); !slices.Equal(got, []string{"sub", "main"}) {
		t.Fatalf("default: %v", got)
	}
	cfg := &config.Config{HomeKit: &config.HomeKitConfig{}, Cameras: []config.Camera{c}}
	before := managerKey(cfg)
	c.HomeKitMain = true
	if got := liveStreams(c); !slices.Equal(got, []string{"main", "sub"}) {
		t.Fatalf("homekit_main: %v", got)
	}
	cfg.Cameras[0] = c
	if managerKey(cfg) == before {
		t.Fatal("homekit_main left the manager key unchanged")
	}
	if got := liveStreams(config.Camera{Streams: []string{"sub"}, HomeKitMain: true}); !slices.Equal(got, []string{"sub"}) {
		t.Fatalf("no main stream: %v", got)
	}
}

// D#75: a camera set to homekit_off is left off the bridge while the others
// stay, and turning it back on rebuilds the bridge with it.
func TestHomeKitOffLeavesTheCameraOffTheBridge(t *testing.T) {
	m := NewManager(ManagerOptions{Dir: t.TempDir()})
	defer m.Stop()
	cfg := &config.Config{
		HomeKit: &config.HomeKitConfig{Name: "off test", Port: freePort(t)},
		Cameras: []config.Camera{
			{Name: "door", Streams: []string{"main", "sub"}},
			{Name: "yard", Streams: []string{"main", "sub"}, HomeKitOff: true},
		},
	}
	if err := m.Apply(cfg); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st.Cameras) != 1 || st.Cameras[0] != "door" {
		t.Fatalf("with yard off: %v", st.Cameras)
	}
	on := *cfg
	on.Cameras = []config.Camera{cfg.Cameras[0], {Name: "yard", Streams: []string{"main", "sub"}}}
	if managerKey(&on) == managerKey(cfg) {
		t.Fatal("turning yard back on does not rebuild the bridge")
	}
	if err := m.Apply(&on); err != nil {
		t.Fatal(err)
	}
	if st := m.Status(); len(st.Cameras) != 2 {
		t.Fatalf("with yard back on: %v", st.Cameras)
	}
}
