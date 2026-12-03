// Package pcm holds the small sound conversions the outputs that re-encode
// a camera's sound share: HomeKit's live view and the RTSP Opus path.
package pcm

// Mono averages interleaved stereo down to one channel.
func Mono(stereo []int16) []int16 {
	out := make([]int16, len(stereo)/2)
	for i := range out {
		out[i] = int16((int32(stereo[2*i]) + int32(stereo[2*i+1])) / 2)
	}
	return out
}

// Resample changes the rate by linear interpolation. It is for a camera
// whose sound is not at the rate an output wants, none so far: rough going
// down, plain going up, intelligible for speech either way.
func Resample(in []int16, from, to int) []int16 {
	if len(in) == 0 || from == to {
		return in
	}
	out := make([]int16, len(in)*to/from)
	for i := range out {
		pos := float64(i) * float64(from) / float64(to)
		j := int(pos)
		if j+1 >= len(in) {
			out[i] = in[len(in)-1]
			continue
		}
		f := pos - float64(j)
		out[i] = int16(float64(in[j])*(1-f) + float64(in[j+1])*f)
	}
	return out
}

// Fade turns a live player's sound down while someone talks through the
// camera, so the talker does not hear their own voice come back from the
// camera's microphone, and up again after. Out over 20 ms, so the first
// word never comes through; back in over 400 ms, so the camera's sound
// returns without a jump. The zero Fade is at full level.
type Fade struct {
	// In is how many samples the fade back in takes, 0 for 400 ms.
	In   int
	down float64 // how far down, 0 for full level, 1 for silent
}

const (
	fadeOut = 1.0 / 320  // per sample at 16 kHz: 20 ms
	fadeIn  = 1.0 / 6400 // 400 ms
)

// Apply fades pcm, 16 kHz, towards silent while muted and towards full
// level otherwise, and returns it. At full level and not muted it returns
// pcm itself; otherwise a copy.
func (f *Fade) Apply(pcm []int16, muted bool) []int16 {
	if !muted && f.down == 0 {
		return pcm
	}
	in := fadeIn
	if f.In > 0 {
		in = 1 / float64(f.In)
	}
	out := make([]int16, len(pcm))
	for i, v := range pcm {
		if muted {
			f.down = min(1, f.down+fadeOut)
		} else {
			f.down = max(0, f.down-in)
		}
		out[i] = int16(float64(v) * (1 - f.down))
	}
	return out
}
