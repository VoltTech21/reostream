package pcm

import "testing"

func level(x []int16) int16 {
	var m int16
	for _, v := range x {
		m = max(m, v, -v)
	}
	return m
}

// Talk's fade: silent 20 ms after muting starts, full level 400 ms after it
// ends, and untouched sound passes through as it is.
func TestFadeIsOutIn20msAndBackIn400ms(t *testing.T) {
	loud := make([]int16, 16)
	for i := range loud {
		loud[i] = 10000
	}
	var f Fade
	if out := f.Apply(loud, false); &out[0] != &loud[0] {
		t.Fatal("unmuted sound at full level was copied")
	}
	for range 20 { // 20 blocks of 1 ms
		f.Apply(loud, true)
	}
	if l := level(f.Apply(loud, true)); l != 0 {
		t.Fatalf("level %d after 20 ms muted, want 0", l)
	}
	if l := level(f.Apply(loud, false)); l > 100 {
		t.Fatalf("level %d 1 ms after unmuting, want a slow start", l)
	}
	for range 400 {
		f.Apply(loud, false)
	}
	if l := level(f.Apply(loud, false)); l != 10000 {
		t.Fatalf("level %d 400 ms after unmuting, want 10000", l)
	}
	if loud[0] != 10000 {
		t.Fatal("Apply changed its input")
	}
}
