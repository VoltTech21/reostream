package control

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

func panoRule() lightRule {
	return lightRules([]config.Camera{{
		Name: "pano", LightFollows: "yard", LightZones: []string{"driveway", "porch"},
	}})[0]
}

func obj(id, label string, zones ...string) frigateObject {
	return frigateObject{ID: id, Camera: "yard", Label: label, CurrentZones: zones}
}

func msg(typ string, o frigateObject) frigateEventMsg { return frigateEventMsg{Type: typ, After: o} }

func TestLightRuleDefaults(t *testing.T) {
	r := panoRule()
	if len(r.Labels) != 1 || r.Labels[0] != "person" || r.Hold != time.Minute || r.Hours {
		t.Fatalf("defaults: %+v", r)
	}
}

func TestLightFollowerOnWhileInZoneThenHold(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.Local)
	if f.want(t0) {
		t.Fatal("on with nothing seen")
	}
	f.event(msg("new", obj("a", "person")), t0)
	if f.want(t0) {
		t.Fatal("a person outside every zone lit it")
	}
	f.event(msg("update", obj("a", "person", "driveway")), t0.Add(time.Second))
	if !f.want(t0.Add(2 * time.Second)) {
		t.Fatal("a person in driveway did not light it")
	}
	if got := f.reason(); got != "person in driveway" {
		t.Fatalf("reason %q", got)
	}
	// still in view long after: no hold involved yet
	if !f.want(t0.Add(5 * time.Minute)) {
		t.Fatal("went out while the person was still in the zone")
	}
	left := t0.Add(5 * time.Minute)
	f.event(msg("update", obj("a", "person")), left)
	if !f.want(left.Add(59 * time.Second)) {
		t.Fatal("went out inside the hold")
	}
	if f.want(left.Add(61 * time.Second)) {
		t.Fatal("still on after the hold")
	}
}

func TestLightFollowerEndsAndIgnores(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.Local)

	car := obj("c", "car", "driveway")
	f.event(msg("new", car), t0)
	other := obj("o", "person", "driveway")
	other.Camera = "front_door"
	f.event(msg("new", other), t0)
	fp := obj("f", "person", "driveway")
	fp.FalsePositive = true
	f.event(msg("new", fp), t0)
	still := obj("s", "person", "porch")
	still.Stationary = true
	f.event(msg("update", still), t0)
	if f.want(t0) {
		t.Fatal("lit by a car, another camera, a false positive or a stationary object")
	}

	f.event(msg("new", obj("p", "person", "porch")), t0)
	f.event(msg("end", obj("p", "person", "porch")), t0.Add(10*time.Second))
	if !f.want(t0.Add(30 * time.Second)) {
		t.Fatal("an end should leave the hold running")
	}
	if f.want(t0.Add(80 * time.Second)) {
		t.Fatal("on after end plus hold")
	}
}

func TestLightFollowerTwoPeopleHoldsForTheLast(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.Local)
	f.event(msg("new", obj("a", "person", "porch")), t0)
	f.event(msg("new", obj("b", "person", "driveway")), t0)
	f.event(msg("end", obj("a", "person", "porch")), t0.Add(time.Second))
	if !f.want(t0.Add(5 * time.Minute)) {
		t.Fatal("went out with b still in view")
	}
}

func TestLightFollowerLostEndGoesStale(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	t0 := time.Date(2026, 12, 7, 20, 0, 0, 0, time.Local)
	f.event(msg("new", obj("a", "person", "porch")), t0)
	if f.want(t0.Add(lightStale + f.rule.Hold + time.Second)) {
		t.Fatal("a lost end kept the light on")
	}
}

func TestLightHours(t *testing.T) {
	r := lightRules([]config.Camera{{Name: "pano", LightFollows: "yard", LightHours: "17:00-07:00"}})[0]
	at := func(h, m int) bool { return r.inHours(time.Date(2026, 12, 7, h, m, 0, 0, time.Local)) }
	for _, c := range []struct {
		h, m int
		want bool
	}{{16, 59, false}, {17, 0, true}, {23, 59, true}, {0, 0, true}, {6, 59, true}, {7, 0, false}, {12, 0, false}} {
		if got := at(c.h, c.m); got != c.want {
			t.Errorf("%02d:%02d in 17:00-07:00 = %v", c.h, c.m, got)
		}
	}
	day := lightRules([]config.Camera{{Name: "x", LightFollows: "x", LightHours: "08:30-18:00"}})[0]
	if !day.inHours(time.Date(2026, 12, 7, 8, 30, 0, 0, time.Local)) || day.inHours(time.Date(2026, 12, 7, 18, 0, 0, 0, time.Local)) {
		t.Error("08:30-18:00 edges")
	}

	f := newLightFollower(r, nil)
	noon := time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local)
	f.event(msg("new", obj("a", "person")), noon)
	if f.want(noon) {
		t.Fatal("lit outside light_hours")
	}
}

// fakeSwitch records what runLightFollower asks for.
type fakeSwitch struct {
	mu    sync.Mutex
	calls []bool
	fail  int
}

func (s *fakeSwitch) set(_ context.Context, _ string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail > 0 {
		s.fail--
		return errors.New("camera did not answer")
	}
	s.calls = append(s.calls, on)
	return nil
}

func (s *fakeSwitch) got() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]bool(nil), s.calls...)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRunLightFollowerSwitchesOnceEachWay(t *testing.T) {
	r := panoRule()
	r.Hold = 50 * time.Millisecond
	f := newLightFollower(r, nil)
	sw := &fakeSwitch{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runLightFollower(ctx, f, sw.set, 5*time.Millisecond); close(done) }()

	f.event(msg("new", obj("a", "person", "porch")), time.Now())
	waitFor(t, "on", func() bool { return len(sw.got()) == 1 })
	f.event(msg("end", obj("a", "person", "porch")), time.Now())
	// lightRetry spaces the off from the on
	time.Sleep(lightRetry)
	waitFor(t, "off", func() bool { return len(sw.got()) == 2 })
	if g := sw.got(); !g[0] || g[1] {
		t.Fatalf("calls %v, want [true false]", g)
	}
	cancel()
	<-done
	if n := len(sw.got()); n != 2 {
		t.Fatalf("%d calls after stopping with the light out, want 2", n)
	}
}

func TestRunLightFollowerPutsOutItsLightOnStop(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	sw := &fakeSwitch{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { runLightFollower(ctx, f, sw.set, 5*time.Millisecond); close(done) }()
	f.event(msg("new", obj("a", "person", "porch")), time.Now())
	waitFor(t, "on", func() bool { return len(sw.got()) == 1 })
	cancel()
	<-done
	if g := sw.got(); len(g) != 2 || g[1] {
		t.Fatalf("calls %v, want the light put out on stop", g)
	}
}

func TestRunLightFollowerRetriesARefusal(t *testing.T) {
	f := newLightFollower(panoRule(), nil)
	sw := &fakeSwitch{fail: 1}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runLightFollower(ctx, f, sw.set, 5*time.Millisecond)
	f.event(msg("new", obj("a", "person", "porch")), time.Now())
	time.Sleep(100 * time.Millisecond)
	if n := len(sw.got()); n != 0 {
		t.Fatalf("retried before lightRetry: %d calls", n)
	}
	time.Sleep(lightRetry)
	waitFor(t, "retry", func() bool { return len(sw.got()) == 1 })
}

func TestDarkRuleWaitsForTheCamerasNight(t *testing.T) {
	r := lightRules([]config.Camera{{Name: "pano", LightFollows: "yard", LightHours: "dark"}})[0]
	if !r.Dark || r.Hours {
		t.Fatalf("rule %+v", r)
	}
	var mu sync.Mutex
	night := false
	f := newLightFollower(r, func() bool { mu.Lock(); defer mu.Unlock(); return night })
	sw := &fakeSwitch{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go runLightFollower(ctx, f, sw.set, 5*time.Millisecond)

	f.event(msg("new", obj("a", "person")), time.Now())
	time.Sleep(50 * time.Millisecond)
	if n := len(sw.got()); n != 0 {
		t.Fatalf("lit by day: %d calls", n)
	}
	mu.Lock()
	night = true
	mu.Unlock()
	waitFor(t, "on at night", func() bool { return len(sw.got()) == 1 })

	// The camera calling it day under its own light does not put it out
	// while the person is still there.
	mu.Lock()
	night = false
	mu.Unlock()
	time.Sleep(lightRetry + 50*time.Millisecond)
	if g := sw.got(); len(g) != 1 {
		t.Fatalf("calls %v after the camera said day with the person still in view", g)
	}
}

func TestNightBook(t *testing.T) {
	var b nightBook
	if b.night("pano") {
		t.Fatal("a camera not heard from is at night")
	}
	if first, changed := b.set("pano", true); !first || changed {
		t.Fatal("the first mode heard is not reported as first")
	}
	if first, changed := b.set("pano", false); first || !changed {
		t.Fatal("a switch is not reported as a change")
	}
	b.set("pano", true)
	if !b.night("pano") || b.night("fisheye") {
		t.Fatal("night not kept per camera")
	}
}

func TestCameraFormKeepsLightFollows(t *testing.T) {
	cam := config.Camera{Name: "pano", Address: "192.0.2.12", Username: "admin", Password: "pw", Streams: []string{"main"},
		LightFollows: "yard", LightLabels: []string{"person"}, LightZones: []string{"driveway", "porch"},
		LightHold: 90, LightHours: "17:00-07:00"}
	text := "[events]\nmqtt = \"127.0.0.1:1883\"\n\n" + cameraBlockText(cam)
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(p)
	if err != nil {
		t.Fatalf("written block does not load: %v\n%s", err, text)
	}
	got := cfg.Cameras[0]
	if got.LightFollows != "yard" || len(got.LightZones) != 2 || got.LightHold != 90 || got.LightHours != "17:00-07:00" || len(got.LightLabels) != 1 {
		t.Fatalf("round trip lost light fields: %+v", got)
	}
}

func TestFirstReportsAreOneLine(t *testing.T) {
	old := reportWindow
	reportWindow = 30 * time.Millisecond
	t.Cleanup(func() { reportWindow = old })
	var buf strings.Builder
	var mu sync.Mutex
	log.SetOutput(writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(p) }))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	s := &Server{}
	s.lightPushed("garage", false)
	s.nightPushed("garage", false)
	time.Sleep(80 * time.Millisecond)
	s.nightPushed("garage", true) // a change: its own line, at once
	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if strings.Count(out, "garage reports: floodlight off, day") != 1 || !strings.Contains(out, "garage: the camera says night") || strings.Count(out, "\n") != 2 {
		t.Fatalf("log:\n%s", out)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestLightFollowerAnyMotion(t *testing.T) {
	r := panoRule()
	r.Labels = []string{lightMotion}
	f := newLightFollower(r, nil)
	t0 := time.Date(2026, 12, 8, 18, 0, 0, 0, time.Local)
	f.event(msg("new", obj("a", "person", "driveway")), t0)
	if f.want(t0) {
		t.Fatal("a person lit a motion-only rule")
	}
	f.motion(true, t0)
	if !f.want(t0.Add(time.Second)) || f.reason() != "motion" {
		t.Fatalf("motion ON did not light it (reason %q)", f.reason())
	}
	f.motion(false, t0.Add(10*time.Second))
	if !f.want(t0.Add(69 * time.Second)) {
		t.Fatal("went out inside the hold after motion OFF")
	}
	if f.want(t0.Add(71 * time.Second)) {
		t.Fatal("still on after the hold")
	}
	// An ON whose OFF was lost goes stale like an object's lost end.
	f.motion(true, t0.Add(time.Hour))
	if f.want(t0.Add(time.Hour + lightStale + r.Hold + time.Second)) {
		t.Fatal("a lost OFF kept the light on")
	}
	if got := describeRule(r); !strings.HasPrefix(got, "any motion") {
		t.Fatalf("describe %q", got)
	}
}

func TestLightLabelChoices(t *testing.T) {
	got := lightLabelChoices([]string{"bus", "car", "person"}, nil, true)
	var names []string
	for _, c := range got {
		names = append(names, c.Name)
		if c.Checked != (c.Value == "person") {
			t.Fatalf("an empty rule should tick person alone: %+v", got)
		}
	}
	if strings.Join(names, ",") != "bus,car,person,any motion" {
		t.Fatalf("choices %v", names)
	}
	// A label the rule names that Frigate has no snapshot of stays offered.
	got = lightLabelChoices(nil, []string{"dog", lightMotion}, true)
	if len(got) != 3 || got[0].Value != "dog" || !got[0].Checked || got[1].Checked || !got[2].Checked {
		t.Fatalf("choices %+v", got)
	}
}
