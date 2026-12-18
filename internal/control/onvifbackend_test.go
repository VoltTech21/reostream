package control

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/onvif"
)

// fakeOps is a camera for the ONVIF backend: it records commands and
// answers position reads from pan, tilt and zoom.
type fakeOps struct {
	mu              sync.Mutex
	calls           []string
	pan, tilt, zoom int
	reads           int
	onDial          func()
	presetsErr      error
}

func (f *fakeOps) rec(format string, a ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onDial != nil {
		f.onDial()
	}
	f.calls = append(f.calls, fmt.Sprintf(format, a...))
}

func (f *fakeOps) got() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeOps) control(_ context.Context, cam Camera, cmd string, speed int) error {
	f.rec("control %s %s %d", cam.Name, cmd, speed)
	return nil
}
func (f *fakeOps) box(_ context.Context, cam Camera, x, y, w, h float64) error {
	f.rec("box %s %.2f %.2f %.2f %.2f", cam.Name, x, y, w, h)
	return nil
}
func (f *fakeOps) zoomTo(_ context.Context, cam Camera, pos int) error {
	f.rec("zoomTo %s %d", cam.Name, pos)
	return nil
}
func (f *fakeOps) preset(_ context.Context, cam Camera, cmd string, id int, name string) error {
	f.rec("preset %s %s %d %s", cam.Name, cmd, id, name)
	return nil
}
func (f *fakeOps) presets(_ context.Context, cam Camera) ([]baichuan.Preset, error) {
	f.rec("presets %s", cam.Name)
	if f.presetsErr != nil {
		return nil, f.presetsErr
	}
	return []baichuan.Preset{{ID: 0, Name: "Gate"}, {ID: 1, Name: "New"}}, nil
}
func (f *fakeOps) removePreset(_ context.Context, cam Camera, id int) error {
	f.rec("remove %s %d", cam.Name, id)
	return nil
}
func (f *fakeOps) position(_ context.Context, cam Camera) (int, int, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.onDial != nil {
		f.onDial()
	}
	f.reads++
	return f.pan, f.tilt, f.zoom, nil
}

func backendConfig(t *testing.T) string {
	t.Helper()
	text := "listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n" +
		"\n[[camera]]\nname = \"yard\"\naddress = \"192.0.2.10\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\n" +
		"\n[[camera]]\nname = \"argus\"\naddress = \"192.0.2.11\"\nuid = \"95270000ABCDEFGH\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\n" +
		"\n[[camera]]\nname = \"plain\"\naddress = \"192.0.2.12\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\n"
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func newBackend(t *testing.T) (*onvifBackend, *fakeOps) {
	t.Helper()
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: backendConfig(t)})
	s.savePtzFacts("yard", ptzFacts{PanTilt: true, Zoom: true, ZoomMin: 0, ZoomMax: 40, Location3D: true,
		Presets: []baichuan.Preset{{ID: 0, Name: "Gate"}}})
	s.savePtzFacts("argus", ptzFacts{PanTilt: true, Location3D: true, Presets: []baichuan.Preset{{ID: 2, Name: "Door"}}})
	f := &fakeOps{pan: 800, tilt: 200, zoom: 10}
	b := newOnvifBackend(s, f, func(c string) string { return "rtsp://reostream:8561/" + c })
	b.settle, b.minMove, b.quiet = 20*time.Millisecond, 400*time.Millisecond, 60*time.Millisecond
	return b, f
}

func TestProfilesFromFacts(t *testing.T) {
	b, _ := newBackend(t)
	ps := b.Profiles()
	if len(ps) != 2 {
		t.Fatalf("profiles %+v", ps)
	}
	byName := map[string]onvif.Profile{}
	for _, p := range ps {
		byName[p.Token] = p
	}
	if y := byName["yard"]; !y.PanTilt || !y.Zoom || !y.FOV || !y.AbsoluteZoom {
		t.Errorf("yard %+v", y)
	}
	// A battery camera gets the arrows and presets, never the FOV move.
	if a := byName["argus"]; !a.PanTilt || a.FOV {
		t.Errorf("argus %+v", a)
	}
}

func TestStatusNeverDials(t *testing.T) {
	b, f := newBackend(t)
	f.onDial = func() { t.Error("Status reached the camera") }
	for i := 0; i < 1000; i++ {
		if _, err := b.Status("yard"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMoveReadsMovingAtOnceAndIdleAfter400ms(t *testing.T) {
	b, _ := newBackend(t)
	start := time.Now()
	if err := b.Relative(context.Background(), "yard", 0.4, 0, 0); err != nil {
		t.Fatal(err)
	}
	if st, _ := b.Status("yard"); !st.PanTiltMoving {
		t.Fatal("not MOVING right after the move was accepted")
	}
	for {
		st, _ := b.Status("yard")
		if !st.PanTiltMoving {
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("still MOVING after 1 s with the camera standing still")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if d := time.Since(start); d < 400*time.Millisecond {
		t.Fatalf("IDLE after %v, under 400 ms", d)
	}
}

// The firmware takes a box that runs past the right or bottom edge, but
// refuses one that starts left of or above the picture (it acks and logs
// "Invalid parameters"), and zooms by the box's larger side. So a box keeps
// Frigate's centre exactly, starts at the edge when it would start before
// it, and keeps one side whole unless the move is both up and left.
func TestRelativeBoxMaths(t *testing.T) {
	cases := []struct {
		x, y, zoom float64
		want       string
	}{
		{0.4, -0.2, 0, "box yard 0.20 0.10 1.00 1.00"},   // right and down
		{0.4, -0.2, 0.5, "box yard 0.45 0.35 0.50 0.50"}, // and zoom in
		{1, 0, 0.5, "box yard 0.75 0.25 0.50 0.50"},      // past the right edge
		{-0.4, -0.2, 0, "box yard 0.00 0.10 0.60 1.00"},  // left: narrower, full height
		{0.4, 0.2, 0, "box yard 0.20 0.00 1.00 0.80"},    // up: shorter, full width
		{-0.4, 0.2, 0, "box yard 0.00 0.00 0.60 0.80"},   // up and left
	}
	for _, c := range cases {
		b, f := newBackend(t)
		b.Relative(context.Background(), "yard", c.x, c.y, c.zoom)
		var boxes []string
		for _, call := range f.got() {
			if strings.HasPrefix(call, "box ") {
				boxes = append(boxes, call)
			}
		}
		if len(boxes) != 1 || boxes[0] != c.want {
			t.Errorf("Relative(%g, %g, %g): %v, want %s", c.x, c.y, c.zoom, boxes, c.want)
		}
	}
}

// Up and left needs a box smaller than the view, which zooms in; with no
// zoom asked for, the zoom goes back to where it was.
func TestUpLeftPutsTheZoomBack(t *testing.T) {
	b, f := newBackend(t)
	b.Relative(context.Background(), "yard", -0.4, 0.2, 0)
	got := strings.Join(f.got(), "|")
	if !strings.Contains(got, "zoomTo yard 10") {
		t.Fatalf("calls %s, want the zoom put back to 10", got)
	}
	b2, f2 := newBackend(t)
	b2.Relative(context.Background(), "yard", -0.4, -0.2, 0)
	if strings.Contains(strings.Join(f2.got(), "|"), "zoomTo") {
		t.Errorf("a move left only touched the zoom: %v", f2.got())
	}
}

// A box can't be bigger than the view, so zooming out goes by position.
func TestRelativeZoomOutByPosition(t *testing.T) {
	b, f := newBackend(t)
	b.Relative(context.Background(), "yard", 0, 0, -0.25)
	got := strings.Join(f.got(), "|")
	if !strings.Contains(got, "box yard 0.00 0.00 1.00 1.00") || !strings.Contains(got, "zoomTo yard 0") {
		t.Fatalf("calls %s", got)
	}
}

func TestAbsoluteZoomMapsTheRange(t *testing.T) {
	b, f := newBackend(t)
	b.AbsoluteZoom(context.Background(), "yard", 0.5)
	if c := f.got(); len(c) != 1 || c[0] != "zoomTo yard 20" {
		t.Fatalf("calls %v", c)
	}
}

func TestContinuousDirections(t *testing.T) {
	b, f := newBackend(t)
	ctx := context.Background()
	b.Continuous(ctx, "yard", 0.5, 0.5, 0)
	b.Continuous(ctx, "yard", 0, -1, 0)
	b.Continuous(ctx, "yard", 0, 0, 0.5)
	b.Continuous(ctx, "yard", -0.5, 0, 0)
	b.Stop(ctx, "yard")
	want := "control yard rightUp 32|control yard down 64|control yard zoomInc 32|control yard left 32|control yard stop 0"
	if got := strings.Join(f.got(), "|"); got != want {
		t.Fatalf("calls %s\nwant  %s", got, want)
	}
}

func TestBatteryProfileWithoutWaking(t *testing.T) {
	b, f := newBackend(t)
	f.onDial = func() { t.Error("woke the battery camera") }
	b.Profiles()
	ps, err := b.Presets(context.Background(), "argus")
	if err != nil || len(ps) != 1 || ps[0].Token != "2" || ps[0].Name != "Door" {
		t.Fatalf("presets %+v %v", ps, err)
	}
	b.Status("argus")
}

func TestPresetsThroughTheBackend(t *testing.T) {
	b, f := newBackend(t)
	ctx := context.Background()
	if err := b.GotoPreset(ctx, "yard", "0"); err != nil {
		t.Fatal(err)
	}
	tok, err := b.SetPreset(ctx, "yard", "", "New")
	if err != nil || tok != "1" {
		t.Fatalf("SetPreset %q %v", tok, err)
	}
	if err := b.RemovePreset(ctx, "yard", "0"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(f.got(), "|")
	for _, want := range []string{"preset yard toPos 0 ", "preset yard setPos 1 New", "remove yard 0"} {
		if !strings.Contains(got, want) {
			t.Errorf("calls lack %q: %s", want, got)
		}
	}
	if err := b.GotoPreset(ctx, "yard", "9"); err != onvif.ErrNoPreset {
		t.Errorf("unknown preset: %v", err)
	}
	if _, err := b.Status("nope"); err != onvif.ErrNoProfile {
		t.Errorf("unknown camera: %v", err)
	}
}

// The emulated 823A saved a preset and then failed the read-back of its
// list; the preset just saved must still be usable.
func TestASavedPresetIsKeptWhenTheListCantBeRead(t *testing.T) {
	b, f := newBackend(t)
	f.presetsErr = fmt.Errorf("baichuan: awaiting reply: timeout")
	tok, err := b.SetPreset(context.Background(), "yard", "", "home")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.GotoPreset(context.Background(), "yard", tok); err != nil {
		t.Fatalf("GotoPreset %s after SetPreset: %v", tok, err)
	}
	ps, _ := b.Presets(context.Background(), "yard")
	found := false
	for _, p := range ps {
		found = found || (p.Token == tok && p.Name == "home")
	}
	if !found {
		t.Fatalf("presets %+v lack %s home", ps, tok)
	}
}

// The firmware reads its motors' position about once a second, so a camera
// still moving reads the same position for up to a second at a time. A
// move is over only once the position has held for longer than that.
func TestAMoveIsNotOverBetweenPositionUpdates(t *testing.T) {
	b, f := newBackend(t)
	b.quiet = 300 * time.Millisecond
	stop := make(chan struct{})
	go func() {
		// The position steps every 200 ms for a second, then holds.
		for i := 0; i < 5; i++ {
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
			f.mu.Lock()
			f.pan += 10
			f.mu.Unlock()
		}
	}()
	defer close(stop)
	start := time.Now()
	b.Relative(context.Background(), "yard", 0.4, 0, 0)
	for time.Since(start) < 900*time.Millisecond {
		if st, _ := b.Status("yard"); !st.PanTiltMoving {
			t.Fatalf("IDLE at %v while the position was still stepping", time.Since(start))
		}
		time.Sleep(10 * time.Millisecond)
	}
	for {
		if st, _ := b.Status("yard"); !st.PanTiltMoving {
			break
		}
		if time.Since(start) > 3*time.Second {
			t.Fatal("still MOVING 2 s after the position stopped")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
