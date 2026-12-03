package talk

import (
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// The camera's own sound during talk, from its talk return.
//
// Every 64 ms of a talk session the camera sends its microphone and what
// its speaker played over the same 64 ms (baichuan.TalkReturn), side by
// side. The video stream's sound carries the same microphone but no time
// of its own (its audio frames' clock is 0, pano 12-03), so the speaker's
// echo can only be found in it by guessing the delay. In the talk return
// it is found exactly: the echo is in the microphone half wherever the
// speaker half has sound, 4 ms later (55 and 66 samples, fisheye and
// pano, 12-03). So while a talk session is open, a live player plays this
// microphone, silenced from where the speaker starts until its echo has
// died away, and the visitor is heard everywhere else. The Reolink app
// mutes the same way while its speaker plays (Riley, 12-03).
//
// How long the echo lasts after the speaker stops is the room's: outdoors
// on the pano it was gone within about 100 ms, indoors on the fisheye it
// rang for about 300 ms (12-03). So the silence is not a fixed length: it
// holds while the microphone stays above the room's own level, measured
// while the speaker is quiet, and lifts as soon as it falls back to it.
//
// It also does not have the gap the stream's sound has: the camera pauses
// that for about 0.7 s at each talk open and close (12-01).

const (
	// refOn is the RMS, per returnStep, at which the speaker half counts
	// as playing; a talker's line between words measured RMS 7 (12-03).
	refOn = 100
	// returnStep is how finely the speaker half is read: 4 ms.
	returnStep = 64
	// returnTailMin is the least the microphone stays silenced after the
	// speaker stops: its 4 ms delay, with room to spare. returnTailMax is
	// the most, however loud the room, so someone answering at once is cut
	// by no more than that.
	returnTailMin = 40 * time.Millisecond
	returnTailMax = 500 * time.Millisecond
	// returnRinging is how far above the room's level the microphone must
	// be for the echo to count as still ringing: 4 dB.
	returnRinging = 1.6
	// returnRamp is the fade at each edge of a silenced stretch, so it
	// does not click: 8 ms.
	returnRamp = 128
)

var returns = struct {
	sync.Mutex
	subs map[string]map[chan []int16]struct{}
}{subs: map[string]map[chan []int16]struct{}{}}

// LiveReturn gives camera's microphone during talk, 1024 samples at 16 kHz
// every 64 ms as the camera sends them, with the talker's own voice
// silenced; nothing arrives outside talk, or from a camera whose talk
// return does not parse. A listener that falls behind loses blocks rather
// than holding the talk session up.
func LiveReturn(camera string) (<-chan []int16, func()) {
	ch := make(chan []int16, 16)
	returns.Lock()
	if returns.subs[camera] == nil {
		returns.subs[camera] = map[chan []int16]struct{}{}
	}
	returns.subs[camera][ch] = struct{}{}
	returns.Unlock()
	return ch, func() {
		returns.Lock()
		delete(returns.subs[camera], ch)
		returns.Unlock()
	}
}

// echoGate silences a talk return's microphone where its speaker played.
// One per talk session: it carries the silence, its fade and the room's
// level across blocks.
type echoGate struct {
	since   int     // samples since the speaker last played
	ringing bool    // the echo has not yet died away
	room    float64 // the microphone's RMS with the speaker long quiet; 0 until measured
	gain    float64 // current gain, 0 silenced to 1 open
}

// apply returns r's microphone with the speaker's echo silenced.
func (g *echoGate) apply(r baichuan.TalkReturn) []int16 {
	tailMin := int(returnTailMin.Seconds() * 16000)
	tailMax := int(returnTailMax.Seconds() * 16000)
	out := make([]int16, len(r.Mic))
	step := 1.0 / returnRamp
	for i := 0; i < len(r.Mic); i += returnStep {
		end := min(i+returnStep, len(r.Mic))
		mic := rmsOf(r.Mic[i:end])
		switch {
		case rmsOf(r.Ref[i:end]) >= refOn:
			g.since, g.ringing = 0, true
		default:
			g.since += end - i
			if g.since >= tailMax {
				// Long after the speaker: this is the room. Its level
				// follows a drop at once and a rise slowly, so a voice at
				// the camera does not raise it much.
				if g.room == 0 || mic < g.room {
					g.room += 0.2 * (mic - g.room)
				} else {
					g.room += 0.01 * (mic - g.room)
				}
			}
		}
		if g.ringing && g.since >= tailMin {
			switch {
			case g.since >= tailMax:
				g.ringing = false
			case g.room > 0 && mic <= g.room*returnRinging:
				// Back down to the room: the echo is gone. It stays
				// open from here until the speaker plays again, so the
				// visitor answering does not reopen the silence.
				g.ringing = false
			}
		}
		for j := i; j < end; j++ {
			if g.ringing {
				g.gain = max(0, g.gain-step)
			} else {
				g.gain = min(1, g.gain+step)
			}
			out[j] = int16(float64(r.Mic[j]) * g.gain)
		}
	}
	return out
}

func publishReturn(camera string, block []int16) {
	returns.Lock()
	defer returns.Unlock()
	for ch := range returns.subs[camera] {
		select {
		case ch <- block:
		default:
		}
	}
}

// newEchoGate starts open, so a session's first block is not faded in
// from silence for no reason, and long after the speaker, so the room is
// measured from the first block.
func newEchoGate() *echoGate {
	return &echoGate{gain: 1, since: int(returnTailMax.Seconds() * 16000)}
}
