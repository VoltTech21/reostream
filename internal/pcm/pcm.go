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
