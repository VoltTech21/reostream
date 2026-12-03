package talk

import (
	"log"
	"math"
	"sort"
	"sync"
	"time"
)

// Muting a live player exactly while the talker's own voice comes back.
//
// Speaking mutes from the talker's first word to muteHold after the last,
// which covers the echo but not tightly: the echo reaches a live player
// about 0.8 s after the talker's sound leaves reostream (pano, 12-03:
// about 0.5 s to the speaker, the rest the camera's stream), so a mute
// that starts at the word comes early and one that must outlast the echo
// comes late, by more than a second in all.
//
// So the talker's sound is kept as it is sent, and matched against the
// stream's: the stream carries it back, as echo, a fixed time later. Once
// that delay is known, the talker's speech moved by it says when the echo
// is in the stream, from its first sound to echoTail after its last.
//
// Timing from the camera's talk return instead, which says when its
// speaker played, was tried first (12-03) and came late at every phrase:
// the return reaches reostream after the stream does.

const (
	envStep = 256 // samples per envelope point, 16 ms at 16 kHz
	// voiceLevel is the RMS at which what the talker sends counts as
	// sound the speaker will play loud enough to come back. A talker's
	// line between words measured RMS 7 (Frigate over WebRTC, 12-03);
	// speech is in the thousands. Kept low because a quiet syllable still
	// comes back loud: the camera's microphone rides its own gain (a 300
	// here let the end of a phrase through, 12-03).
	voiceLevel = 100
	// echoTail is how long the echo goes on after the speaker stops: the
	// room's reverberation, and the envelope's own step.
	echoTail = 300 * time.Millisecond
	// echoLead starts the mute this much before the echo is due, against
	// jitter in when frames arrive.
	echoLead = 100 * time.Millisecond
	// The echo's delay behind the talker is searched up to lagMax,
	// over the last lagWindow of both, every lagEvery.
	lagMax    = 2 * time.Second
	lagWindow = 6 * time.Second
	lagEvery  = 500 * time.Millisecond
	// lagMatch is how alike the two must be for a lag to be believed.
	lagMatch = 0.55
	keep     = 10 * time.Second
)

type envPoint struct {
	at time.Time
	v  float64 // log RMS
}

type echoCam struct {
	name         string
	mu           sync.Mutex
	talker, strm []envPoint  // what the talker sent, and the stream's sound
	voiced       []time.Time // envelope points at which the talker sent voice
	lastTalk     time.Time
	lag          time.Duration
	lagKnown     bool
	lagAt        time.Time
	lags         []time.Duration // recent estimates, for a median
}

var echoes = struct {
	sync.Mutex
	m map[string]*echoCam
}{m: map[string]*echoCam{}}

func echoFor(camera string) *echoCam {
	echoes.Lock()
	defer echoes.Unlock()
	e := echoes.m[camera]
	if e == nil {
		e = &echoCam{name: camera}
		echoes.m[camera] = e
	}
	return e
}

func envOf(pcm []int16) float64 {
	return math.Log10(rmsOf(pcm) + 10)
}

// noteTalker records what a talker sent through camera, pcm at rate,
// sent at at.
func noteTalker(camera string, pcm []int16, rate int, at time.Time) {
	if rate <= 0 || len(pcm) == 0 {
		return
	}
	e := echoFor(camera)
	e.mu.Lock()
	defer e.mu.Unlock()
	step := max(1, rate*envStep/16000)
	n := max(1, len(pcm)/step)
	for i := range n {
		part := pcm[i*step : min(len(pcm), (i+1)*step)]
		t := at.Add(-time.Duration(len(pcm)-i*step) * time.Second / time.Duration(rate))
		e.talker = append(e.talker, envPoint{t, envOf(part)})
		if rmsOf(part) >= voiceLevel {
			e.voiced = append(e.voiced, t)
		}
	}
	e.lastTalk = at
	e.trim(at)
}

func (e *echoCam) trim(now time.Time) {
	cut := now.Add(-keep)
	for len(e.talker) > 0 && e.talker[0].at.Before(cut) {
		e.talker = e.talker[1:]
	}
	for len(e.strm) > 0 && e.strm[0].at.Before(cut) {
		e.strm = e.strm[1:]
	}
	for len(e.voiced) > 0 && e.voiced[0].Before(cut) {
		e.voiced = e.voiced[1:]
	}
}

// LiveMute says whether a live player should have pcm, the camera's
// stream sound decoded at 16 kHz and arrived at at, muted because it
// carries the talker's own voice. It also learns from pcm, so a live
// player calls it for everything it plays, muted or not.
func LiveMute(camera string, pcm []int16, at time.Time) bool {
	e := echoFor(camera)
	e.mu.Lock()
	n := len(pcm) / envStep
	for i := range n {
		t := at.Add(time.Duration(i) * envStep * time.Second / 16000)
		e.strm = append(e.strm, envPoint{t, envOf(pcm[i*envStep : (i+1)*envStep])})
	}
	// Learn while the talker's sound can still be in the stream.
	talking := at.Sub(e.lastTalk) <= lagMax+lagWindow
	if talking && at.Sub(e.lagAt) >= lagEvery {
		e.lagAt = at
		e.estimateLag()
	}
	var muted bool
	timed := e.lagKnown
	if timed {
		// What the talker sent at p is back in the stream at p+lag, so
		// this stretch of stream carries echo if the talker sent voice
		// within [at-lag-echoTail, end-lag+echoLead].
		end := at.Add(time.Duration(len(pcm)) * time.Second / 16000)
		from, to := at.Add(-e.lag-echoTail), end.Add(-e.lag+echoLead)
		i := sort.Search(len(e.voiced), func(i int) bool { return !e.voiced[i].Before(from) })
		muted = i < len(e.voiced) && !e.voiced[i].After(to)
	}
	e.trim(at)
	e.mu.Unlock()
	if !timed {
		return Speaking(camera)
	}
	return muted
}

// estimateLag finds the lag at which the stream's envelope best matches
// what the talker sent over the last lagWindow, and keeps the median of the
// recent ones that matched well. The delay is the camera's and the
// network's, so it carries over from one talk session to the next.
func (e *echoCam) estimateLag() {
	if len(e.talker) < 2 || len(e.strm) < 2 || len(e.voiced) == 0 {
		return
	}
	end := e.strm[len(e.strm)-1].at
	start := end.Add(-lagWindow)
	var s []envPoint
	for _, p := range e.strm {
		if !p.at.Before(start) {
			s = append(s, p)
		}
	}
	if len(s) < int(lagWindow/(16*time.Millisecond))/2 {
		return
	}
	// The talker's envelope at a time, by nearest point; silence where
	// nothing was sent.
	quiet := math.Log10(10)
	talkerAt := func(t time.Time) float64 {
		i := sort.Search(len(e.talker), func(i int) bool { return !e.talker[i].at.Before(t) })
		if i == len(e.talker) || (i > 0 && t.Sub(e.talker[i-1].at) < e.talker[i].at.Sub(t)) {
			i--
		}
		if i < 0 {
			return quiet
		}
		if d := e.talker[i].at.Sub(t); d > 32*time.Millisecond || d < -32*time.Millisecond {
			return quiet
		}
		return e.talker[i].v
	}
	best, bestR := time.Duration(0), -1.0
	for lag := time.Duration(0); lag <= lagMax; lag += 16 * time.Millisecond {
		a := make([]float64, len(s))
		b := make([]float64, len(s))
		for i, p := range s {
			a[i], b[i] = talkerAt(p.at.Add(-lag)), p.v
		}
		if r := corr(a, b); r > bestR {
			best, bestR = lag, r
		}
	}
	if bestR < lagMatch {
		return
	}
	e.lags = append(e.lags, best)
	if len(e.lags) > 7 {
		e.lags = e.lags[1:]
	}
	m := append([]time.Duration(nil), e.lags...)
	sort.Slice(m, func(i, j int) bool { return m[i] < m[j] })
	lag := m[len(m)/2]
	// Believe it once three estimates agree: a single good-looking match
	// can be a syllable lining up with the wrong one (a first guess of
	// 320 ms against a true 820, 12-03).
	agree := 0
	for _, l := range m {
		if (l - lag).Abs() <= 64*time.Millisecond {
			agree++
		}
	}
	if agree < 3 {
		return
	}
	if !e.lagKnown || (lag-e.lag).Abs() > 32*time.Millisecond {
		log.Printf("talk: %s: the talker's voice comes back %d ms later (match %.2f)", e.name, lag.Milliseconds(), bestR)
	}
	e.lag, e.lagKnown = lag, true
}

func corr(a, b []float64) float64 {
	var ma, mb float64
	for i := range a {
		ma += a[i]
		mb += b[i]
	}
	ma /= float64(len(a))
	mb /= float64(len(b))
	var cv, va, vb float64
	for i := range a {
		x, y := a[i]-ma, b[i]-mb
		cv += x * y
		va += x * x
		vb += y * y
	}
	if va == 0 || vb == 0 {
		return 0
	}
	return cv / math.Sqrt(va*vb)
}
