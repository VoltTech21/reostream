package talk

import (
	"sync"
	"time"
)

// Live listening during talk. While a talk session is open on a camera,
// players that are only ever live (the Home app's live view) play silence
// in place of the camera's sound, so the talker never hears themselves:
// walkie-talkie style, as the Reolink app's push to talk. The streams a
// recorder reads keep both sides, as the camera's own recordings do.
//
// Ducking the microphone only while the speaker played, from the talk
// return's two halves, was built and tried first (12-01, the fisheye from
// another room). It took the talker's voice from the speaker down 30 dB,
// but a camera riding its own microphone gain hears the talker through a
// closed door at RMS 7,000 to 13,000 even with the speaker silent, before
// and between the speaker's words, and that came through. Echo
// cancellation fared worse: the speaker is driven hard and the microphone
// clips, and even the best linear filter fitted after the fact removed
// 2 dB.

var live = struct {
	sync.Mutex
	subs map[string]map[chan []int16]struct{}
	at   map[string]time.Time // each camera's last publish
}{subs: map[string]map[chan []int16]struct{}{}, at: map[string]time.Time{}}

// speakingHold is how long after the last block Speaking still says yes:
// three of the camera's 64 ms blocks, past any gap in its sending.
const speakingHold = 200 * time.Millisecond

// Speaking reports whether someone talking through camera has spoken
// within muteHold, the same signal Listen gives, for a player that would
// rather ask than be told: the RTSP Opus path, read live by go2rtc.
func Speaking(camera string) bool {
	live.Lock()
	defer live.Unlock()
	return time.Since(live.at[camera]) <= speakingHold
}

// Listen gives silence, in blocks of 1024 samples at 16 kHz paced by the
// camera's own talk return, while someone talking through the camera has
// spoken within muteHold; nothing arrives otherwise. A listener that falls behind loses blocks
// rather than holding the talk session up.
func Listen(camera string) (<-chan []int16, func()) {
	ch := make(chan []int16, 16)
	live.Lock()
	if live.subs[camera] == nil {
		live.subs[camera] = map[chan []int16]struct{}{}
	}
	live.subs[camera][ch] = struct{}{}
	live.Unlock()
	return ch, func() {
		live.Lock()
		delete(live.subs[camera], ch)
		live.Unlock()
	}
}

func publish(camera string, pcm []int16) {
	live.Lock()
	defer live.Unlock()
	live.at[camera] = time.Now()
	for ch := range live.subs[camera] {
		select {
		case ch <- pcm:
		default:
		}
	}
}

// muteHold is how long after the talker's last speech live players stay
// muted: their last words still have to come out of the speaker, back
// into the camera's microphone and through the stream, well under a
// second. Muting for the whole talk session, which stays open 3 s after
// the last word so the next one is not clipped, kept the view silent too
// long (12-01).
var muteHold = 1200 * time.Millisecond

// Share tells camera's live listeners someone is talking, a block of
// silence for each block the camera sends back while the talker has spoken
// within muteHold. Call once, right after Open.
func (s *Session) Share(camera string) {
	s.mu.Lock()
	s.camera = camera
	s.mu.Unlock()
	MarkOpened(camera)
	hold := muteHold
	go func() {
		rec := startCapture(camera)
		defer rec.close()
		gate := newEchoGate()
		for r := range s.Returns() {
			rec.add(r)
			publishReturn(camera, gate.apply(r))
			if time.Since(time.Unix(0, s.voiced.Load())) < hold {
				publish(camera, make([]int16, len(r.Mic)))
			}
		}
	}()
}

// opened is when a talk session to each camera was last shared: someone
// answering through it, from the page, RTSP or the Home app.
var opened struct {
	sync.Mutex
	at map[string]time.Time
}

// MarkOpened records someone starting to talk through camera now. Share
// calls it; so may a talker that does not share.
func MarkOpened(camera string) {
	opened.Lock()
	defer opened.Unlock()
	if opened.at == nil {
		opened.at = map[string]time.Time{}
	}
	opened.at[camera] = time.Now()
}

// LastOpened is when someone last started talking through camera, zero if
// never since reostream started. A doorbell's auto reply asks it whether
// the press was answered.
func LastOpened(camera string) time.Time {
	opened.Lock()
	defer opened.Unlock()
	return opened.at[camera]
}
