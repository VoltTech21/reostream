package talk

import (
	"testing"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// The microphone is silenced exactly where the speaker half played, plus
// returnTail, and left alone everywhere else, across block boundaries.
func TestEchoGateSilencesWhereTheSpeakerPlayed(t *testing.T) {
	g := newEchoGate()
	var out []int16
	// Four blocks of 1024. The speaker plays samples 1500 to 2000 only.
	for b := range 4 {
		r := baichuan.TalkReturn{Mic: make([]int16, 1024), Ref: make([]int16, 1024)}
		for i := range r.Mic {
			r.Mic[i] = 8000
			if n := b*1024 + i; n >= 1500 && n < 2000 {
				r.Ref[i] = 5000
			}
		}
		out = append(out, g.apply(r)...)
	}
	tail := int(returnTail.Seconds() * 16000)
	for i, v := range out {
		switch {
		case i < 1400 && v != 8000:
			t.Fatalf("sample %d is %d before the speaker played, want 8000", i, v)
		case i >= 1500+returnRamp && i < 2000+tail && v != 0:
			t.Fatalf("sample %d is %d while the echo is due, want 0", i, v)
		case i >= 2048+tail+returnRamp && v != 8000:
			t.Fatalf("sample %d is %d after the echo, want 8000", i, v)
		}
	}
}
