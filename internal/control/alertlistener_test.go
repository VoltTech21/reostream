package control

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/alarms"
)

// With no MQTT or Frigate, an in-process listener (HomeKit) still gets the
// relay running and hears each change; without it the relay stays off.
func TestAnAlertListenerRunsTheRelayWithoutMQTT(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	cfg := "listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n" +
		"\n[[camera]]\nname = \"door\"\naddress = \"192.0.2.10\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, noCamera(Options{ConfigPath: path, AllowNoPassword: true}))
	s.syncRelay()
	s.relay.mu.Lock()
	off := s.relay.handle == nil
	s.relay.mu.Unlock()
	if !off {
		t.Fatal("the relay runs with nothing to send to")
	}

	heard := make(chan alarms.Change, 1)
	s.SetAlertListener(func(c alarms.Change) { heard <- c })
	t.Cleanup(func() {
		s.SetAlertListener(nil)
		s.syncRelay()
	})
	s.syncRelay()
	s.relay.mu.Lock()
	h := s.relay.handle
	s.relay.mu.Unlock()
	if h == nil {
		t.Fatal("the relay is off with a listener set")
	}
	h(alarms.Change{Camera: "door", Kind: "motion", On: true, Time: time.Now()})
	select {
	case c := <-heard:
		if c.Camera != "door" || !c.On {
			t.Fatalf("heard %+v", c)
		}
	case <-time.After(time.Second):
		t.Fatal("the listener heard nothing")
	}
}
