package talk

import (
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// The echo's delay is learned by matching what the talker sent against the
// stream, and the mute then covers the echo where it lands in the stream,
// not the talker's words: on with the echo, off echoTail after it.
func TestLiveMuteFollowsTheEchoInTheStream(t *testing.T) {
	const cam = "echo-test"
	const lag = 800 * time.Millisecond
	r := rand.New(rand.NewPCG(1, 2))
	t0 := time.Unix(1_000_000, 0)
	const chunk = 320 // 20 ms at 16 kHz, as a client sends
	// The talker speaks in syllables from 4 to 8 s, in two phrases with a
	// pause between; the stream is a noisy street with the echo in it.
	level := func(sec float64) float64 {
		if sec < 4 || sec >= 8 || (sec >= 5.8 && sec < 6.4) {
			return 0
		}
		return 5000 * math.Abs(math.Sin(sec*7))
	}
	var sent [][]int16
	for c := range 12 * 50 {
		at := float64(c) / 50
		p := make([]int16, chunk)
		for i := range p {
			p[i] = int16(r.NormFloat64() * level(at))
		}
		sent = append(sent, p)
	}
	// Interleave, as in life: the talker's chunk at its time, the stream's
	// 64 ms frames at theirs.
	var muted []bool
	frame := 1024
	c := 0
	for f := range 12 * 16000 / frame {
		ft := t0.Add(time.Duration(f*frame) * time.Second / 16000)
		for c < len(sent) && t0.Add(time.Duration(c+1)*20*time.Millisecond).Before(ft) {
			noteTalker(cam, sent[c], 16000, t0.Add(time.Duration(c+1)*20*time.Millisecond))
			c++
		}
		s := make([]int16, frame)
		for i := range s {
			sec := float64(f*frame+i) / 16000
			echo := level(sec - lag.Seconds())
			s[i] = int16(r.NormFloat64()*(400+300*math.Sin(sec*2)) + r.NormFloat64()*echo*1.5)
		}
		muted = append(muted, LiveMute(cam, s, ft))
	}
	e := echoFor(cam)
	if !e.lagKnown || (e.lag-lag).Abs() > 32*time.Millisecond {
		t.Fatalf("lag %v (known %v), want about %v", e.lag, e.lagKnown, lag)
	}
	// From the second phrase on, the delay is known: the mute is on over
	// its echo and off once that has passed.
	for f, m := range muted {
		sec := float64(f*frame) / 16000
		switch {
		case sec >= 7.3 && sec < 8.7 && !m:
			t.Errorf("frame at %.2f s, inside the echo, not muted", sec)
		case sec >= 9.1 && m:
			t.Errorf("frame at %.2f s, after the echo, muted", sec)
		}
	}
}
