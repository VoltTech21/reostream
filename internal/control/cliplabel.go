package control

import (
	"context"
	"log"
	"strings"
	"time"

	"github.com/VoltTech21/reostream/internal/alarms"
	"github.com/VoltTech21/reostream/internal/baichuan"
)

// A battery camera's motion is seen from its waking, which says nothing of
// what woke it (#37). The camera does classify it: each clip it saves to
// its card carries the types it saw ("people,other"), the same tags the
// Recordings tab colours clips by. So once the motion has ended and the
// clip is written, the card's list is read once and the clip's types go
// out as events of their own, a little after the motion.

// clipLabelWaits are the pauses before each read of the card. The camera
// recorded for 32 s on each wake on 11-06, about as long as the motion
// lasts here, so the first read comes just after its clip closes; the
// second catches a clip that ran longer. Vars so a test can shorten them.
var clipLabelWaits = []time.Duration{5 * time.Second, 20 * time.Second}

// clipLabelHold is how long a label from a clip stays on.
var clipLabelHold = 10 * time.Second

// clipLabelSlack widens the motion's span when matching a clip: the
// camera starts recording a moment before the wake is seen.
const clipLabelSlack = 10 * time.Second

// clipKinds maps a card's record type to the event kind it goes out as.
// Types that say only that something moved ("md", "other") are left out:
// the motion has already gone out.
var clipKinds = map[string]string{
	"people":  "person",
	"face":    "face",
	"vehicle": "vehicle",
	"dog_cat": "animal",
	"package": "package",
	"visitor": "visitor",
}

// clipLabels are the event kinds of the clips that overlap from..to, and
// whether any clip did.
func clipLabels(files []baichuan.RecordFile, from, to time.Time) (kinds []string, found bool) {
	seen := map[string]bool{}
	for _, f := range files {
		if f.End.Before(from.Add(-clipLabelSlack)) || f.Start.After(to) {
			continue
		}
		found = true
		for _, t := range strings.Split(f.Type, ",") {
			if k := clipKinds[strings.TrimSpace(t)]; k != "" && !seen[k] {
				seen[k] = true
				kinds = append(kinds, k)
			}
		}
	}
	return kinds, found
}

// readClipLabels reads camera's card for the clips of the motion from..to.
// It reports done unless the card answered and had no clip for it yet: a
// failed read is not tried again, since each read wakes the camera, and a
// camera with no card fails every time.
func (s *Server) readClipLabels(camera string, from, to time.Time) (kinds []string, done bool) {
	cam, err := s.byName(camera)
	if err != nil {
		return nil, true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	release, ok := sdAcquire(ctx, camera, 20*time.Second)
	if !ok {
		return nil, true
	}
	defer release()
	conn, err := s.sdConn(ctx, cam)
	if err != nil {
		log.Printf("control: %s: reading the card for what the motion was: %v", camera, err)
		return nil, true
	}
	var files []baichuan.RecordFile
	for _, day := range []time.Time{from, to} {
		if len(files) > 0 && sameDay(day, from) {
			break
		}
		var fs []baichuan.RecordFile
		if fs, err = conn.RecordFiles(ctx, day); err != nil {
			break
		}
		files = append(files, fs...)
	}
	sdDone(camera, conn, err == nil)
	if err != nil {
		log.Printf("control: %s: reading the card for what the motion was: %v", camera, err)
		return nil, true
	}
	return clipLabels(files, from, to)
}

// labelMotion reads what the clip of a battery camera's motion from..to
// was tagged with, and sends each type as an event of its own.
func (r *eventRelay) labelMotion(camera string, from, to time.Time) {
	r.mu.Lock()
	read := r.label
	r.mu.Unlock()
	if read == nil {
		return
	}
	for _, wait := range clipLabelWaits {
		time.Sleep(wait)
		kinds, done := read(camera, from, to)
		if !done {
			continue
		}
		if len(kinds) == 0 {
			return
		}
		r.mu.Lock()
		h := r.handle
		r.mu.Unlock()
		if h == nil {
			return
		}
		log.Printf("control: %s: the camera's clip of that motion is tagged %s", camera, strings.Join(kinds, ", "))
		for _, k := range kinds {
			h(alarms.Change{Camera: camera, Kind: k, On: true, Time: time.Now()})
		}
		time.Sleep(clipLabelHold)
		for _, k := range kinds {
			h(alarms.Change{Camera: camera, Kind: k, On: false, Time: time.Now()})
		}
		return
	}
}
