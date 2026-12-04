package talk

import (
	"math"
	"testing"
)

// tone is n samples of a sine at freq Hz, sampled at rate, at amplitude amp.
func tone(freq float64, rate, n int, amp float64) []int16 {
	out := make([]int16, n)
	for i := range out {
		out[i] = int16(amp * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
	}
	return out
}

func rms(s []int16) float64 {
	var sum float64
	for _, v := range s {
		sum += float64(v) * float64(v)
	}
	return math.Sqrt(sum / float64(len(s)))
}

// convertInBlocks runs in through one resampler in browser-sized blocks, as
// the page sends it, so state carried across calls is exercised.
func convertInBlocks(in []int16, inRate, outRate, block int) []int16 {
	var r resampler
	var out []int16
	for i := 0; i < len(in); i += block {
		end := min(i+block, len(in))
		out = r.convert(out, in[i:end], inRate, outRate)
	}
	return out
}

// Sound from a browser at 48 kHz reaches a 16 kHz camera as it would have
// from a browser that made 16 kHz itself: speech passes at full level, and
// what the camera cannot carry (above 8 kHz) is removed instead of folding
// back down as a whistle or a lisp (#55, Firefox ESR 140 sends 48 kHz).
func TestDownsamplingKeepsSpeechAndDropsWhatWouldAlias(t *testing.T) {
	const amp = 10000
	voice := convertInBlocks(tone(1000, 48000, 48000, amp), 48000, 16000, 1024)
	if got := rms(voice[1600:]) / (amp / math.Sqrt2); got < 0.9 || got > 1.1 {
		t.Fatalf("a 1 kHz tone came out at %.2f of its level, want about 1", got)
	}
	hiss := convertInBlocks(tone(10000, 48000, 48000, amp), 48000, 16000, 1024)
	got := 20 * math.Log10(rms(hiss[1600:])/(amp/math.Sqrt2))
	t.Logf("10 kHz tone after: %.0f dB", got)
	if got > -40 {
		t.Fatalf("a 10 kHz tone, which a 16 kHz camera cannot carry, came out at %.0f dB, want below -40 (it folds to 6 kHz otherwise)", got)
	}
	if n := len(voice); n < 15990 || n > 16010 {
		t.Fatalf("one second at 48 kHz became %d samples, want 16000", n)
	}
}

// Upsampling and equal rates are untouched by the filter.
func TestResamplerPassesEqualRatesThrough(t *testing.T) {
	in := tone(1000, 16000, 1600, 10000)
	if out := convertInBlocks(in, 16000, 16000, 320); len(out) != len(in) || out[100] != in[100] {
		t.Fatal("equal rates were changed")
	}
}
