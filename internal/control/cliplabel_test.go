package control

import (
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/alarms"
	"github.com/VoltTech21/reostream/internal/baichuan"
)

func TestAClipsTypesBecomeEventKinds(t *testing.T) {
	at := time.Date(2026, 11, 30, 21, 4, 0, 0, time.Local)
	files := []baichuan.RecordFile{
		{Type: "people", Start: at.Add(-time.Hour), End: at.Add(-time.Hour + 30*time.Second)},
		// The camera starts recording just before the wake is seen.
		{Type: "people,vehicle,other", Start: at.Add(-3 * time.Second), End: at.Add(32 * time.Second)},
		{Type: "dog_cat", Start: at.Add(2 * time.Hour), End: at.Add(2*time.Hour + 30*time.Second)},
	}
	kinds, found := clipLabels(files, at, at.Add(30*time.Second))
	if !found || len(kinds) != 2 || kinds[0] != "person" || kinds[1] != "vehicle" {
		t.Fatalf("got %v %v, want person and vehicle from the clip of that motion only", kinds, found)
	}
	if kinds, found := clipLabels(files[:1], at, at.Add(30*time.Second)); found || kinds != nil {
		t.Fatalf("an hour-old clip matched: %v", kinds)
	}
	other := []baichuan.RecordFile{{Type: "other", Start: at, End: at.Add(30 * time.Second)}}
	if kinds, found := clipLabels(other, at, at.Add(30*time.Second)); !found || len(kinds) != 0 {
		t.Fatalf("a clip tagged only other gave %v %v, want found with no kinds", kinds, found)
	}
}

// #37: a battery camera's motion goes out as motion when it wakes, and the
// camera's own label for it from the clip on its card once that is written.
func TestABatteryCamerasMotionIsLabelledFromItsClip(t *testing.T) {
	oldWaits, oldHold := clipLabelWaits, clipLabelHold
	clipLabelWaits, clipLabelHold = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond}, 10*time.Millisecond
	defer func() { clipLabelWaits, clipLabelHold = oldWaits, oldHold }()

	var mu sync.Mutex
	var got []alarms.Change
	reads := 0
	r := &eventRelay{}
	r.handle = func(c alarms.Change) { mu.Lock(); got = append(got, c); mu.Unlock() }
	r.label = func(camera string, from, to time.Time) ([]string, bool) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		if !to.After(from) {
			t.Errorf("read for %v..%v", from, to)
		}
		// The clip is not on the card yet at the first read.
		return []string{"person"}, reads > 1
	}
	r.batteryMotion("garden", true)
	time.Sleep(5 * time.Millisecond)
	r.batteryMotion("garden", false)

	want := []string{"motion on", "motion off", "person on", "person off"}
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		var seen []string
		for _, c := range got {
			state := "off"
			if c.On {
				state = "on"
			}
			seen = append(seen, c.Kind+" "+state)
		}
		n := reads
		mu.Unlock()
		if len(seen) == len(want) {
			for i := range want {
				// The two motion changes go out on goroutines of their own.
				if i >= 2 && seen[i] != want[i] {
					t.Fatalf("got %v, want %v", seen, want)
				}
			}
			if n != 2 {
				t.Fatalf("%d reads of the card, want 2", n)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("got %v, want %v", seen, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A camera with no card, or one that would not answer, is read once: every
// read wakes it.
func TestAFailedCardReadIsNotRetried(t *testing.T) {
	oldWaits := clipLabelWaits
	clipLabelWaits = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { clipLabelWaits = oldWaits }()
	reads := 0
	r := &eventRelay{handle: func(alarms.Change) {}}
	r.label = func(string, time.Time, time.Time) ([]string, bool) { reads++; return nil, true }
	r.labelMotion("garden", time.Now().Add(-30*time.Second), time.Now())
	if reads != 1 {
		t.Fatalf("%d reads, want 1", reads)
	}
}
