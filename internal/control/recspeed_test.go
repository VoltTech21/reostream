package control

import (
	"io/fs"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// #61: the recordings player offers 0.25x to 16x, starts at 1x, and keeps
// the speed when the next clip loads, which resets playbackRate to
// defaultPlaybackRate.
func TestTheRecordingsPlayerHasASpeedControl(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "one")})
	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	w := httptest.NewRecorder()
	s.render(w, httptest.NewRequest("GET", "/cameras/one/recordings", nil), "recordings.html",
		recPage{Title: "one", Cam: "one", Days: []time.Time{day}, Day: day})
	body := w.Body.String()
	for _, r := range []string{"0.25", "0.5", "1", "2", "4", "8", "16"} {
		if !strings.Contains(body, `data-rate="`+r+`"`) {
			t.Errorf("no %sx", r)
		}
	}
	if !strings.Contains(body, `data-rate="1" aria-checked="true"`) || strings.Count(body, `aria-checked="true"`) != 2 {
		t.Error("the speed does not start at 1x alone (the other checked option is the Sub stream)")
	}
	js, err := fs.ReadFile(assetFS, "assets/rec.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "video.defaultPlaybackRate = r") {
		t.Error("rec.js does not set defaultPlaybackRate, so the next clip would play at 1x")
	}
}
