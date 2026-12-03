package talk

import (
	"math"
	"math/rand/v2"
	"testing"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// gateRun feeds a room of steady noise at RMS 500 through the gate in blocks
// of 1024, with the speaker playing a tone from 0.5 s to 1.5 s and its echo
// in the microphone, ringing on after the speaker stops with the given time
// constant. Someone at the camera speaks, loud, from answer on (0 for no
// one). It returns the gate's output.
func gateRun(ring float64, answer float64) (out, mic []int16) {
	r := rand.New(rand.NewPCG(7, 8))
	n := 3 * 16000
	ref := make([]int16, n)
	mic = make([]int16, n)
	for i := range n {
		t := float64(i) / 16000
		v := r.NormFloat64() * 500
		tone := math.Sin(2 * math.Pi * 1000 * t)
		switch {
		case t >= 0.5 && t < 1.5:
			ref[i] = int16(4000 * tone)
			v += 13000 * tone
		case t >= 1.5:
			v += 13000 * tone * math.Exp(-(t-1.5)/ring)
		}
		if answer > 0 && t >= answer {
			v += r.NormFloat64() * 6000
		}
		mic[i] = int16(max(-32768, min(32767, v)))
	}
	g := newEchoGate()
	for i := 0; i+1024 <= n; i += 1024 {
		out = append(out, g.apply(baichuan.TalkReturn{Mic: mic[i : i+1024], Ref: ref[i : i+1024]})...)
	}
	return out, mic
}

// The first moment after the speaker stops at which the output is the
// microphone again, in seconds after it stopped.
func reopensAfter(out, mic []int16) float64 {
	for i := int(1.5 * 16000); i+64 < len(out); i += 64 {
		if rmsOf(out[i:i+64]) > 0.9*rmsOf(mic[i:i+64]) {
			return float64(i)/16000 - 1.5
		}
	}
	return math.Inf(1)
}

// Silent while the speaker plays and until its echo has died away, however
// long that is in the room, then the room again.
func TestEchoGateHoldsUntilTheEchoDiesAway(t *testing.T) {
	for _, tc := range []struct {
		name     string
		ring     float64
		min, max float64 // when it should reopen, seconds after the speaker stops
	}{
		{"outdoors, dry", 0.02, 0.03, 0.12},
		{"indoors, echoey", 0.12, 0.25, 0.45},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, mic := gateRun(tc.ring, 0)
			// Before the speaker: the room, untouched.
			for i := 16000 / 10; i < 16000*4/10; i++ {
				if out[i] != mic[i] {
					t.Fatalf("sample %d changed before the speaker played", i)
				}
			}
			// While it plays: silent.
			if l := rmsOf(out[int(0.55*16000):int(1.45*16000)]); l > 1 {
				t.Fatalf("RMS %.0f while the speaker played, want silence", l)
			}
			at := reopensAfter(out, mic)
			t.Logf("reopened %.0f ms after the speaker stopped", at*1000)
			if at < tc.min || at > tc.max {
				t.Fatalf("reopened %.0f ms after the speaker stopped, want %.0f to %.0f", at*1000, tc.min*1000, tc.max*1000)
			}
		})
	}
}

// Someone answering the moment the talker stops is cut by no more than
// returnTailMax, and once heard is not silenced again.
func TestEchoGateLetsAnAnswerThrough(t *testing.T) {
	out, mic := gateRun(0.12, 1.55)
	at := reopensAfter(out, mic)
	if at > returnTailMax.Seconds()+0.02 {
		t.Fatalf("the answer was cut for %.0f ms, want at most %v", at*1000, returnTailMax)
	}
	from := int((1.5 + at + 0.05) * 16000)
	if l, m := rmsOf(out[from:]), rmsOf(mic[from:]); l < 0.95*m {
		t.Fatalf("after reopening the answer plays at RMS %.0f of %.0f", l, m)
	}
}
