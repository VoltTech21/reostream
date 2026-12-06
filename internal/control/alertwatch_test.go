package control

import (
	"reflect"
	"testing"

	"github.com/VoltTech21/reostream/internal/config"
)

// Every wired camera behind an NVR is watched for alerts, all of one
// recorder's over a single connection; a camera on its own keeps its own.
func TestAlertWatchesGroupEachRecordersCameras(t *testing.T) {
	main := []string{"main"}
	cams := []config.Camera{
		{Name: "front", Address: "10.0.0.5", Streams: main},
		{Name: "porch", Address: "10.0.0.20", Channel: 0, Streams: main},
		{Name: "yard", Address: "10.0.0.20", Channel: 2, Streams: main},
		{Name: "gate", Address: "10.0.0.20", Channel: 3},                                 // no streams
		{Name: "hubcam", Address: "10.0.0.30", Channel: 1, Battery: true, Streams: main}, // sleeps
		{Name: "shed", Address: "10.0.0.40", Channel: 1, Streams: main},
		{Name: "doorbell", UID: "95270000ABCDEF", Streams: main},
	}
	single, recs := alertWatches(cams)
	if !reflect.DeepEqual(single, []string{"front"}) {
		t.Fatalf("single: %v", single)
	}
	if len(recs) != 2 {
		t.Fatalf("recorders: %+v", recs)
	}
	if recs[0].dial != "porch" || !reflect.DeepEqual(recs[0].channels, map[int]string{0: "porch", 2: "yard"}) {
		t.Fatalf("first recorder: %+v", recs[0])
	}
	if recs[1].dial != "shed" || !reflect.DeepEqual(recs[1].channels, map[int]string{1: "shed"}) {
		t.Fatalf("second recorder: %+v", recs[1])
	}
}
