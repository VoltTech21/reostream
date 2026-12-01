package control

import (
	"net/url"
	"strings"
	"testing"

	"github.com/VoltTech21/reostream/internal/config"
)

// #44: the setup page adds a camera the probe found allows one connection
// with one_connection, and the line is written to its block.
func TestAddingAOneConnectionCameraWritesTheSetting(t *testing.T) {
	cfg := &config.Config{}
	form := url.Values{
		"name": {"d800"}, "address": {"192.0.2.20"}, "username": {"admin"}, "password": {"x"},
		"streams": {"main", "sub"}, "one_connection": {"1"},
	}
	if err := applyCameraForm(cfg, form); err != nil {
		t.Fatal(err)
	}
	cam, _ := cameraNamed(cfg, "d800")
	if !cam.OneConnection {
		t.Fatal("one_connection was not set")
	}
	if !strings.Contains(cameraBlockText(cam), "one_connection = true\n") {
		t.Fatalf("block has no one_connection line:\n%s", cameraBlockText(cam))
	}
}

// The camera form has no field for one_connection or record_talk, so an
// edit keeps them: editing used to drop record_talk.
func TestEditingACameraKeepsOneConnectionAndSaveTalk(t *testing.T) {
	cfg := &config.Config{Cameras: []config.Camera{{
		Name: "d800", Address: "192.0.2.20", Username: "admin", Password: "x",
		Streams: []string{"main", "sub"}, OneConnection: true, RecordTalk: true,
	}}}
	form := url.Values{
		"name": {"d800"}, "address": {"192.0.2.21"}, "username": {"admin"}, "password": {passwordUnchanged},
		"streams": {"main", "sub"},
	}
	if err := applyCameraForm(cfg, form); err != nil {
		t.Fatal(err)
	}
	if c := cfg.Cameras[0]; !c.OneConnection || !c.RecordTalk || c.Address != "192.0.2.21" {
		t.Fatalf("after an edit: %+v, want one_connection and record_talk kept", c)
	}
}

// one_connection is for a camera on its own: a battery camera or one behind
// a recorder is refused, and so is a zoom lens, which a shared connection
// does not ask for the way a camera wants.
func TestOneConnectionIsRefusedWhereItCannotWork(t *testing.T) {
	for _, tc := range []struct {
		name string
		cam  config.Camera
	}{
		{"battery", config.Camera{Name: "b", Address: "192.0.2.29", UID: "95270000ABCDEFGH", Streams: []string{"main"}, OneConnection: true}},
		{"behind a recorder", config.Camera{Name: "n", Address: "192.0.2.30", Channel: 2, Streams: []string{"main"}, OneConnection: true}},
		{"zoom", config.Camera{Name: "z", Address: "192.0.2.31", Streams: []string{"main", "zoom"}, OneConnection: true}},
	} {
		cfg := &config.Config{Cameras: []config.Camera{tc.cam}}
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "one_connection") {
			t.Errorf("%s: got %v, want one_connection refused", tc.name, err)
		}
	}
	ok := &config.Config{Cameras: []config.Camera{{Name: "d", Address: "192.0.2.20", Streams: []string{"main", "sub"}, OneConnection: true}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a camera on its own was refused: %v", err)
	}
}
