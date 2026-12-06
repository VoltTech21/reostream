package control

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// A camera the scan finds on its own address and also on a found NVR
// (the NVR's channel has the camera's own name) is marked with where it
// is on the NVR. A name two channels share, a camera with no name, and a
// camera that could not be read are left alone.
func TestAScannedCameraAlsoOnAScannedNVRIsLinkedToItsChannel(t *testing.T) {
	found := []DiscoveredCamera{
		{Address: "10.0.0.20", Report: CameraReport{Recorder: true, RecorderCams: []RecorderCam{
			{Channel: 0, Name: "Front Door", Online: true},
			{Channel: 1, Name: "Yard", Online: true},
			{Channel: 2, Name: "Yard", Online: true},
			{Channel: 3, Name: "Garage", Online: true},
		}}},
		{Address: "10.0.0.31", Report: CameraReport{DeviceName: "front door", Streams: []StreamReport{{Name: "main"}}}},
		{Address: "10.0.0.32", Report: CameraReport{DeviceName: "Yard", Streams: []StreamReport{{Name: "main"}}}},
		{Address: "10.0.0.33", Report: CameraReport{Streams: []StreamReport{{Name: "main"}}}},
		{Address: "10.0.0.34", Report: CameraReport{DeviceName: "Garage", Err: "wrong password"}},
		{Address: "10.0.0.35", Report: CameraReport{DeviceName: "Porch", Streams: []StreamReport{{Name: "main"}}}},
	}
	linkToRecorders(found)
	if f := found[1]; f.OnRecorder != "10.0.0.20" || f.OnChannel != 0 {
		t.Fatalf("front door: %+v", f)
	}
	for _, f := range found[2:] {
		if f.OnRecorder != "" {
			t.Fatalf("%s should not be linked: %+v", f.Address, f)
		}
	}
}

// A linked camera's card is unticked and says where it is on the NVR, so
// the default adds each camera once, through the NVR.
func TestALinkedCameraIsUntickedAndPointsAtTheNVR(t *testing.T) {
	s := newTestServer(t, Options{ConfigPath: writeDiscoverConfig(t, "elsewhere", "192.0.2.99")})
	cam := DiscoveredCamera{Address: "10.0.0.31", Suggested: "front_door", OnRecorder: "10.0.0.20", OnChannel: 0,
		Report: CameraReport{Model: "RLC-810A", DeviceName: "Front Door", Streams: []StreamReport{{Name: "main", Codec: "h264", Width: 3840, Height: 2160}}}}
	w := httptest.NewRecorder()
	s.renderCard(w, httptest.NewRequest("GET", "/setup", nil), cam)
	body := w.Body.String()
	if strings.Contains(body, `value="10.0.0.31" checked`) {
		t.Fatalf("linked camera is ticked:\n%s", body)
	}
	if !strings.Contains(body, "10.0.0.20") || !strings.Contains(body, "channel 0") {
		t.Fatalf("card does not point at the NVR channel:\n%s", body)
	}
}
