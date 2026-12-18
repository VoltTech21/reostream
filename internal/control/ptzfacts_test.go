package control

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// Frigate reads a camera's profile and presets once, when it starts, so
// they must be there after a reostream restart without waking a battery
// camera to find out.
func TestPtzFactsSurviveARestart(t *testing.T) {
	cfg := writeTestConfig(t, "cam1")
	noDial := func(context.Context, Camera) (*baichuan.Conn, error) {
		t.Error("dialled the camera")
		return nil, errors.New("no")
	}
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: cfg, Dial: noDial})
	want := ptzFacts{PanTilt: true, Zoom: true, ZoomMin: 0, ZoomMax: 41, Location3D: true,
		Presets: []baichuan.Preset{{ID: 0, Name: "Gate"}, {ID: 3, Name: "Drive"}}}
	if err := s.savePtzFacts("cam1", want); err != nil {
		t.Fatal(err)
	}
	s2 := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: cfg, Dial: noDial})
	got, ok := s2.ptzFactsFor("cam1")
	if !ok {
		t.Fatal("facts not found after a restart")
	}
	if !got.PanTilt || !got.Location3D || got.ZoomMax != 41 || len(got.Presets) != 2 || got.Presets[1].Name != "Drive" {
		t.Fatalf("got %+v", got)
	}
	if _, ok := s2.ptzFactsFor("nobody"); ok {
		t.Error("facts for a camera never seen")
	}
}

func TestLocation3DFromAbility(t *testing.T) {
	ability := []byte(`{"Ability":{"abilityChn":[{"ptzCtrl":{"permit":7,"ver":2},"supportPtz3DLocation":{"permit":6,"ver":1}}],"push":{"permit":6,"ver":1}}}`)
	if !location3D(ability, "") {
		t.Error("supportPtz3DLocation ver 1 not read as 3D location")
	}
	off := []byte(`{"Ability":{"abilityChn":[{"supportPtz3DLocation":{"permit":0,"ver":0}}]}}`)
	if location3D(off, "IPC_523SD10") {
		t.Error("ver 0 in the ability list read as 3D location")
	}
}

func TestLocation3DFromFirmwareWhenWebOff(t *testing.T) {
	if !location3D(nil, "IPC_523SD10") || !location3D(nil, "IPC_NT2NA48MPSD12") {
		t.Error("a 3D firmware with no ability list not read as 3D location")
	}
	if location3D(nil, "IPC_529SD78MP") {
		t.Error("TrackMix firmware read as 3D location")
	}
}

func TestADeletedPresetLeavesTheKeptList(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1")})
	s.savePtzFacts("cam1", ptzFacts{PanTilt: true, Presets: []baichuan.Preset{{ID: 0, Name: "Gate"}, {ID: 3, Name: "Drive"}}})
	s.forgetPtzPreset("cam1", 3)
	f, _ := s.ptzFactsFor("cam1")
	if len(f.Presets) != 1 || f.Presets[0].ID != 0 {
		t.Fatalf("presets %+v", f.Presets)
	}
}

// Reading a camera's PTZ facts costs camera round trips and a web API
// login, so the Live tab only does it when ONVIF is on, and then hourly.
func TestPtzFactsAreLearnedOnlyWithONVIFOn(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1")})
	if s.shouldLearnPtz("cam1") {
		t.Error("learns PTZ facts with ONVIF off")
	}
	s.onvifOn.Store(true)
	if !s.shouldLearnPtz("cam1") {
		t.Error("doesn't learn PTZ facts with ONVIF on and none kept")
	}
	s.savePtzFacts("cam1", ptzFacts{PanTilt: true, Read: time.Now()})
	if s.shouldLearnPtz("cam1") {
		t.Error("relearns facts read a moment ago")
	}
}
