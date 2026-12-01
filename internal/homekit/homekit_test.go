package homekit

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// The code reostream makes is kept, so the code a person wrote down still
// pairs after a restart; one set in the config wins.
func TestTheSetupCodeIsMadeOnceAndKept(t *testing.T) {
	dir := t.TempDir()
	first, err := setupCode(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !config.ValidHomeKitPin(first) {
		t.Fatalf("made %q, not a code HomeKit takes", first)
	}
	if again, _ := setupCode(dir, ""); again != first {
		t.Fatalf("second start made %q, first %q", again, first)
	}
	if fi, err := os.Stat(filepath.Join(dir, "setup-code")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("setup-code file: %v %v, want mode 0600", fi, err)
	}
	if got, _ := setupCode(dir, "135-79-246"); got != "13579246" {
		t.Fatalf("configured code read as %q", got)
	}
	if _, err := setupCode(dir, "12345678"); err == nil {
		t.Fatal("a code HomeKit refuses was taken")
	}
}

// A camera keeps its id when another is added before it in the list or
// removed, so the Home app keeps its room and name.
func TestAccessoryIDsStayPut(t *testing.T) {
	dir := t.TempDir()
	a, err := accessoryIDs(dir, []string{"front_door", "lounge"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := accessoryIDs(dir, []string{"back_door", "lounge"})
	if err != nil {
		t.Fatal(err)
	}
	if b["lounge"] != a["lounge"] {
		t.Fatalf("lounge moved from %d to %d", a["lounge"], b["lounge"])
	}
	seen := map[uint64]string{1: "bridge"}
	for n, id := range b {
		if other, dup := seen[id]; dup {
			t.Fatalf("%s and %s share id %d", n, other, id)
		}
		seen[id] = n
	}
}

func TestDisplayNamesAreOnesTheHomeAppTakes(t *testing.T) {
	for in, want := range map[string]string{
		"front_door":  "Front door",
		"cam-19":      "Cam-19",
		"__pano__":    "Pano",
		"shop front!": "Shop front",
		"___":         "Camera",
	} {
		if got := displayName(in); got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"v0.2.13": "0.2.13", "v0.2.14-rc1": "0.2.14", "dev": "0.0.0", "": "0.0.0"} {
		if got := firmware(in); got != want {
			t.Errorf("firmware %q -> %q, want %q", in, got, want)
		}
	}
}

// The snapshot route answers only a paired, verified session, and the
// camera is asked at most once per snapAge for each stream.
func TestSnapshotsNeedAPairingAndAreReused(t *testing.T) {
	asked := 0
	b, err := New(Options{Dir: t.TempDir(), Port: 1, Cameras: []Camera{{Name: "front_door"}},
		Snap: func(ctx context.Context, cam, stream string) ([]byte, error) {
			asked++
			return []byte("JPEG " + cam + " " + stream), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	if b.Paired() {
		t.Fatal("a new bridge says it is paired")
	}
	w := httptest.NewRecorder()
	b.serveResource(w, httptest.NewRequest("POST", "/resource", strings.NewReader(`{"resource-type":"image","image-width":640,"image-height":360,"aid":2}`)))
	if w.Code != http.StatusForbidden || asked != 0 {
		t.Fatalf("unpaired request: %d, camera asked %d times", w.Code, asked)
	}

	for i := 0; i < 3; i++ {
		img, err := b.snap(context.Background(), "front_door", "sub")
		if err != nil || string(img) != "JPEG front_door sub" {
			t.Fatalf("snap %q %v", img, err)
		}
	}
	if asked != 1 {
		t.Fatalf("camera asked %d times for three stills inside snapAge", asked)
	}
	b.snapFor = time.Nanosecond
	time.Sleep(time.Millisecond)
	b.snap(context.Background(), "front_door", "sub")
	if asked != 2 {
		t.Fatal("an old still was handed out again")
	}
}

// Each camera's sensor is on while any of its alerts is: motion, or an
// object on a camera that reports only objects. A camera the bridge does
// not hold, a battery camera say, is ignored.
func TestTheMotionSensorFollowsEveryAlert(t *testing.T) {
	b, err := New(Options{Dir: t.TempDir(), Port: 1, Cameras: []Camera{{Name: "front_door", Motion: true}, {Name: "pano", Motion: true}, {Name: "nvr_cam"}}})
	if err != nil {
		t.Fatal(err)
	}
	if b.motion["nvr_cam"] != nil {
		t.Fatal("a camera whose motion never reaches reostream got a sensor")
	}
	b.Alert("nvr_cam", "motion", true) // ignored, not a crash
	on := func(cam string) bool { return b.motion[cam].MotionDetected.Value() }
	b.Alert("pano", "vehicle", true)
	b.Alert("garden", "motion", true)
	if !on("pano") || on("front_door") {
		t.Fatal("an object did not trip its own camera's sensor alone")
	}
	b.Alert("front_door", "motion", true)
	b.Alert("front_door", "person", true)
	b.Alert("front_door", "motion", false)
	if !on("front_door") {
		t.Fatal("the sensor went off while a person was still seen")
	}
	b.Alert("front_door", "person", false)
	b.Alert("pano", "vehicle", false)
	if on("front_door") || on("pano") {
		t.Fatal("a sensor stayed on with nothing reported")
	}
}
