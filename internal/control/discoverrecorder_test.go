package control

import (
	"context"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeRecorderConfig names one camera on channel ch of the recorder at addr.
func writeRecorderConfig(t *testing.T, addr string, ch int) string {
	t.Helper()
	text := "listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n\n" +
		"[[camera]]\nname = \"front_bay\"\naddress = \"" + addr + "\"\nchannel = " + string(rune('0'+ch)) +
		"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"sub\"]\n"
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func stubRecorder(cams ...RecorderCam) func(context.Context, string, string, string) CameraReport {
	return func(context.Context, string, string, string) CameraReport {
		return CameraReport{Model: "NVR, 960H, 12 channels", Recorder: true, RecorderCams: cams}
	}
}

func sweepLoopback(t *testing.T, s *Server) DiscoverResult {
	t.Helper()
	p, err := parseSweepRange(loopbackRange)
	if err != nil {
		t.Fatal(err)
	}
	return s.discover(context.Background(), []netip.Prefix{p}, "admin", "")
}

// Found on a real NVR: with Front Bay (channel 1) added, the search hid
// the whole NVR, so Rear Bay (channel 2) could not be added through Setup.
func TestANVRWithOneChannelAddedStillOffersItsOtherChannels(t *testing.T) {
	port := listenLoopback(t, "127.0.0.2")
	s := newTestServer(t, Options{
		ConfigPath: writeRecorderConfig(t, "127.0.0.2", 1),
		Probe:      stubRecorder(RecorderCam{Channel: 1, Name: "Front Bay", Online: true}, RecorderCam{Channel: 2, Name: "Rear Bay", Online: true}),
	})
	s.sweepPort = port

	res := sweepLoopback(t, s)
	for _, f := range res.Found {
		if f.Address != "127.0.0.2" {
			continue
		}
		added := map[int]bool{}
		for _, c := range f.Report.RecorderCams {
			added[c.Channel] = c.Added
		}
		if !added[1] || added[2] {
			t.Fatalf("Added by channel = %v, want channel 1 added and channel 2 not", added)
		}
		if res.Configured != 0 {
			t.Errorf("Configured = %d, want 0: the NVR is offered, not skipped", res.Configured)
		}
		return
	}
	t.Fatalf("the NVR with a free channel is not in the result: %+v", res)
}

func TestANVRWithEveryChannelAddedIsCountedAsConfigured(t *testing.T) {
	port := listenLoopback(t, "127.0.0.2")
	s := newTestServer(t, Options{
		ConfigPath: writeRecorderConfig(t, "127.0.0.2", 1),
		Probe:      stubRecorder(RecorderCam{Channel: 1, Name: "Front Bay", Online: true}),
	})
	s.sweepPort = port

	res := sweepLoopback(t, s)
	for _, f := range res.Found {
		if f.Address == "127.0.0.2" {
			t.Fatalf("NVR with nothing left to add was offered: %+v", f)
		}
	}
	if res.Configured != 1 {
		t.Errorf("Configured = %d, want 1", res.Configured)
	}
}

func TestAnAddedChannelHasNoCheckbox(t *testing.T) {
	s := newTestServer(t, Options{ConfigPath: writeDiscoverConfig(t, "elsewhere", "192.0.2.99")})
	cam := DiscoveredCamera{Address: "10.0.0.20", Report: CameraReport{Model: "NVR", Recorder: true, RecorderCams: []RecorderCam{
		{Channel: 1, Name: "Front Bay", Online: true, Added: true},
		{Channel: 2, Name: "Rear Bay", Online: true},
	}}}
	w := httptest.NewRecorder()
	s.renderCard(w, httptest.NewRequest("GET", "/setup", nil), cam)
	body := w.Body.String()
	if strings.Contains(body, `value="10.0.0.20#1"`) {
		t.Fatalf("added channel 1 can be ticked again:\n%s", body)
	}
	if !strings.Contains(body, `value="10.0.0.20#2" checked`) {
		t.Fatalf("channel 2 is not offered:\n%s", body)
	}
	if !strings.Contains(body, "already added") {
		t.Fatalf("channel 1 does not say it is already added:\n%s", body)
	}
}
