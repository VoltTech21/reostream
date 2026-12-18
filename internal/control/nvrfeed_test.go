package control

import (
	"slices"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

func TestNVRPayloads(t *testing.T) {
	for _, c := range []struct {
		in     string
		on     bool
		labels []string
	}{
		{"ON", true, nil},
		{"OFF", false, nil},
		{"", false, nil},
		{"person", true, []string{"person"}},
		{"person:87%,car:61%", true, []string{"person", "car"}},
		{"person:87%;person:52%", true, []string{"person"}},
		{"Front Door triggered", true, nil},
		{`{"on": false}`, false, nil},
		{`{"state": "ON", "label": "dog"}`, true, []string{"dog"}},
		{`{"labels": ["person", "car"]}`, true, []string{"person", "car"}},
		{`{"memo": "person:90%"}`, true, []string{"person"}},
	} {
		on, labels := parseNVRPayload([]byte(c.in))
		if on != c.on || !slices.Equal(labels, c.labels) {
			t.Errorf("%q: got %v %q, want %v %q", c.in, on, labels, c.on, c.labels)
		}
	}
}

func TestNVRTopicCamera(t *testing.T) {
	g := newNVRGeneric("BlueIris/{camera}/alert", nil)
	if g.sub != "BlueIris/+/alert" {
		t.Fatalf("subscribes to %q", g.sub)
	}
	if m := g.match.FindStringSubmatch("BlueIris/drive.way/alert"); m == nil || m[1] != "drive.way" {
		t.Fatalf("camera from topic: %q", m)
	}
	g = newNVRGeneric("home/cam_{camera}/state", nil)
	if m := g.match.FindStringSubmatch("home/cam_yard/state"); g.sub != "home/+/state" || m == nil || m[1] != "yard" {
		t.Fatalf("partial level: %q %q", g.sub, m)
	}
}

// A Blue Iris alert lights a rule on any alert and a rule on person, and
// one that never says OFF ends a minute later.
func TestNVRAlertDrivesRules(t *testing.T) {
	var got []frigateEventMsg
	g := newNVRGeneric("BlueIris/{camera}/alert", []nvrListener{{event: func(m frigateEventMsg, _ time.Time) { got = append(got, m) }}})
	t0 := time.Now()
	g.alert("yard", true, []string{"person"}, t0)
	any := newLightFollower(lightRule{Frigate: "yard", Labels: []string{nvrAlert}, Hold: time.Second}, nil)
	person := newLightFollower(lightRule{Frigate: "yard", Labels: []string{"person"}, Hold: time.Second}, nil)
	dog := newLightFollower(lightRule{Frigate: "yard", Labels: []string{"dog"}, Hold: time.Second}, nil)
	for _, m := range got {
		any.event(m, t0)
		person.event(m, t0)
		dog.event(m, t0)
	}
	if !any.want(t0) || !person.want(t0) || dog.want(t0) {
		t.Fatalf("any %v person %v dog %v", any.want(t0), person.want(t0), dog.want(t0))
	}
	got = nil
	g.expireAt(t0.Add(nvrPulse - time.Second))
	if len(got) != 0 {
		t.Fatalf("ended early: %v", got)
	}
	g.expireAt(t0.Add(nvrPulse))
	if len(got) != 2 {
		t.Fatalf("want both labels ended, got %v", got)
	}
	for _, m := range got {
		if m.Type != "end" {
			t.Fatalf("%v", m)
		}
		person.event(m, t0.Add(nvrPulse))
	}
	if person.want(t0.Add(nvrPulse + 2*time.Second)) {
		t.Fatal("still lit after the end and the hold")
	}

	// A recorder that has said OFF once is trusted to say it again.
	got = nil
	g.alert("yard", false, nil, t0)
	g.alert("yard", true, nil, t0)
	g.expireAt(t0.Add(time.Hour))
	if len(got) != 1 || got[0].Type != "new" {
		t.Fatalf("expired one that says OFF: %v", got)
	}
}

type markSeen struct {
	target, from string
	on           bool
}

func TestMarksDoNotLoop(t *testing.T) {
	var seen []markSeen
	m := newMarker([]markRule{
		{Camera: "a", NVRName: "a", Targets: []string{"b"}, ByNVR: true},
		{Camera: "b", NVRName: "b", Targets: []string{"a"}, ByNVR: true},
	}, func(target, from, _ string, on bool, _ time.Time) { seen = append(seen, markSeen{target, from, on}) })
	t0 := time.Now()
	obj := func(cam, id, typ, sub string) frigateEventMsg {
		o := frigateObject{ID: id, Camera: cam, Label: "person"}
		if sub != "" {
			o.SubLabel = []byte(`"` + sub + `"`)
		}
		return frigateEventMsg{Type: typ, After: o}
	}
	m.event(obj("a", "1", "new", ""), t0)
	// Frigate reports the mark's own event on b, and Blue Iris would
	// report b's trigger as an alert: neither marks a back.
	m.event(obj("b", "2", "new", "from a"), t0)
	m.event(obj("b", "3", "new", ""), t0)
	m.event(obj("a", "1", "update", ""), t0.Add(time.Second))
	m.event(obj("a", "1", "end", ""), t0.Add(2*time.Second))
	m.event(obj("b", "3", "new", ""), t0.Add(3*time.Second))
	want := []markSeen{{"b", "a", true}, {"b", "a", false}}
	if !slices.Equal(seen, want) {
		t.Fatalf("got %v, want %v", seen, want)
	}
	// Once b has been quiet a while, its own detections mark again.
	m.event(obj("b", "4", "new", ""), t0.Add(2*time.Second+markQuiet))
	if len(seen) != 3 || seen[2] != (markSeen{"a", "b", true}) {
		t.Fatalf("b did not mark a after the quiet: %v", seen)
	}
}

func TestMarksByCamera(t *testing.T) {
	var seen []markSeen
	m := newMarker([]markRule{{Camera: "a", Targets: []string{"b", "c"}}},
		func(target, from, _ string, on bool, _ time.Time) { seen = append(seen, markSeen{target, from, on}) })
	t0 := time.Now()
	m.camera("a", "motion", true, t0)
	m.camera("a", "person", true, t0)
	m.camera("a", "vehicle", true, t0)
	m.camera("a", "person", false, t0)
	if len(seen) != 2 {
		t.Fatalf("one mark each while either holds: %v", seen)
	}
	m.camera("a", "vehicle", false, t0)
	if len(seen) != 4 || seen[2].on || seen[3].on {
		t.Fatalf("both end with the last: %v", seen)
	}
	m.event(frigateEventMsg{Type: "new", After: frigateObject{ID: "x", Camera: "a", Label: "person"}}, t0)
	if len(seen) != 4 {
		t.Fatal("a camera-marked rule took the NVR's event")
	}
}

func TestMarkConfig(t *testing.T) {
	base := func() *config.Config {
		return &config.Config{Cameras: []config.Camera{
			{Name: "a", Address: "192.0.2.1", Streams: []string{"main"}},
			{Name: "b", Address: "192.0.2.2", Streams: []string{"main"}},
		}}
	}
	c := base()
	c.Cameras[0].AlsoMark = []string{"b"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.Cameras[0].AlsoMark = []string{"a"}
	if c.Validate() == nil {
		t.Error("a camera marking itself passed")
	}
	c.Cameras[0].AlsoMark = []string{"z"}
	if c.Validate() == nil {
		t.Error("marking a camera that is not there passed")
	}
	c = base()
	c.Events = &config.EventsConfig{NVR: "zoneminder"}
	if c.Validate() == nil {
		t.Error("an unknown nvr passed")
	}
	c.Events = &config.EventsConfig{NVR: "blueiris", NVRTopic: "BlueIris/alert"}
	if c.Validate() == nil {
		t.Error("a topic without {camera} passed")
	}
	if (config.EventsConfig{NVR: "blueiris"}).NVRTopicFor() != "BlueIris/{camera}/alert" {
		t.Error("blue iris default topic")
	}
	if !c.Cameras[0].MarksByNVR(&config.EventsConfig{MQTT: "x:1883"}) || c.Cameras[0].MarksByNVR(nil) {
		t.Error("mark_by default")
	}
}
