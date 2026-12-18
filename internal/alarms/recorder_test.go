package alarms

import (
	"fmt"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

func push(t *testing.T, items ...string) []baichuan.AlarmEvent {
	t.Helper()
	doc := `<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1">`
	for _, it := range items {
		doc += it
	}
	doc += `</AlarmEventList></body>`
	ev, err := baichuan.ParseAlarmEvents([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func event(ch int, status, ai string) string {
	return fmt.Sprintf(`<AlarmEvent version="1.1"><channelId>%d</channelId><status>%s</status><AItype>%s</AItype><recording>0</recording><timeStamp>0</timeStamp></AlarmEvent>`, ch, status, ai)
}

// One connection to an NVR hears every channel. Each change goes to the
// camera on that channel, a push that names only some channels leaves the
// others as they were, and a channel no camera is configured for is
// ignored.
func TestRecorderPushesGoToEachChannelsCamera(t *testing.T) {
	r := newChannelRouter(map[int]string{0: "porch", 2: "yard"})
	now := time.Now()

	got := r.push(now, push(t, event(2, "MD", "people")))
	if len(got) != 2 || got[0].Camera != "yard" || got[1].Camera != "yard" {
		t.Fatalf("yard motion and person: %+v", got)
	}
	got = r.push(now, push(t, event(0, "MD", "none")))
	if len(got) != 1 || got[0].Camera != "porch" || got[0].Kind != "motion" || !got[0].On {
		t.Fatalf("porch motion only, yard untouched: %+v", got)
	}
	if got := r.push(now, push(t, event(5, "MD", "none"))); len(got) != 0 {
		t.Fatalf("channel with no camera: %+v", got)
	}
	got = r.push(now, push(t, event(0, "none", "none"), event(2, "none", "none")))
	if len(got) != 3 {
		t.Fatalf("everything ends: %+v", got)
	}
}

// A lost connection ends whatever was on for every camera behind it.
func TestRecorderResetEndsEveryCamera(t *testing.T) {
	r := newChannelRouter(map[int]string{0: "porch", 1: "yard"})
	now := time.Now()
	r.push(now, push(t, event(0, "MD", "none"), event(1, "MD", "vehicle")))
	got := r.reset(now)
	if len(got) != 3 {
		t.Fatalf("porch motion, yard motion and vehicle end: %+v", got)
	}
	if again := r.reset(now); len(again) != 0 {
		t.Fatalf("second reset: %+v", again)
	}
}
