// Package talk plays audio from an RTSP client through a camera's speaker.
//
// The camera side is internal/baichuan's: OpenTalk negotiates the session and
// Talk carries the blocks. What this package adds is the conversion between
// the two ends. An RTSP back channel arrives as G.711 at 8 kHz in packets of
// whatever size the client chose; the cameras surveyed here take IMA ADPCM at
// 16 kHz in blocks of exactly 1024 samples. So audio is resampled to the
// camera's rate, collected until a whole block is there, and sent a block at
// a time.
package talk

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VoltTech21/reostream/internal/adpcm"
	"github.com/VoltTech21/reostream/internal/baichuan"
)

// Dialer opens a fresh connection to one camera.
type Dialer func(ctx context.Context) (*baichuan.Conn, error)

// openTimeout bounds login plus negotiation. A person pressing the talk
// button is waiting on it, so failing in seconds beats a long hang.
const openTimeout = 10 * time.Second

// Session is one talk session on its own camera connection, separate from
// the ones carrying video, so talking never risks a stream.
type Session struct {
	mu      sync.Mutex
	conn    *baichuan.Conn
	rate    int
	enc     adpcm.Encoder
	pending []int16
	rs      resampler
	lim     limiter
	gain    float64 // linear; 0 until SetGain, read as 1
	closed  bool

	// returns carries the camera's talk return blocks, its microphone and
	// what its speaker played (baichuan.TalkReturn), for echo cancellation.
	// read drains the connection for the whole session, which it must: the
	// camera sends two messages every 64 ms while talk is open, and a
	// connection nobody reads stops reading altogether once its buffer of
	// 256 is full, about 8 s in. closeAck is closed when the camera answers
	// talk close.
	returns  chan baichuan.TalkReturn
	closeAck chan struct{}
	// camera is the name Share was given, for the echo's timing.
	camera string
	// voiced is when Write last carried speech, unix nanoseconds: live
	// players are muted from then until muteHold after (see Share).
	voiced atomic.Int64
}

// speechLevel is the RMS at which what Write is given counts as speech,
// not a room's noise.
const speechLevel = 1000

// returnBacklog is how many return blocks wait for a slow reader, about 2 s;
// beyond it the oldest go, since a late block is no use to an echo
// canceller.
const returnBacklog = 32

// Returns gives the camera's talk return blocks, in order, until the session
// closes. A camera whose returns do not parse sends nothing here.
func (s *Session) Returns() <-chan baichuan.TalkReturn { return s.returns }

func (s *Session) read() { drain(s.conn.Messages(), s.returns, s.closeAck) }

// drain reads a talk connection's messages until they end: return blocks to
// returns, dropping the oldest when nobody keeps up, and the camera's answer
// to talk close to closeAck. It closes returns when done.
func drain(msgs <-chan baichuan.Message, returns chan baichuan.TalkReturn, closeAck chan struct{}) {
	defer close(returns)
	acked := false
	for m := range msgs {
		switch m.Header.MsgID {
		case baichuan.MsgIDTalk:
			r, ok := baichuan.ParseTalkReturn(m.Payload)
			if !ok {
				continue
			}
			select {
			case returns <- r:
			default:
				select {
				case <-returns:
				default:
				}
				select {
				case returns <- r:
				default:
				}
			}
		case baichuan.MsgIDTalkClose:
			if !acked {
				acked = true
				close(closeAck)
			}
		}
	}
}

// SetGain sets the talk gain in dB (config talk_gain_db) for what Write
// sends from now on.
func (s *Session) SetGain(db int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gain = math.Pow(10, float64(db)/20)
}

// Open dials the camera and negotiates a talk session.
func Open(ctx context.Context, dial Dialer) (*Session, error) {
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	conn, err := dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("talk: dial: %w", err)
	}
	f, err := baichuan.OpenTalk(ctx, conn)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("talk: %w", err)
	}
	if f.SampleRate <= 0 {
		conn.Close()
		return nil, fmt.Errorf("talk: camera offered sample rate %d", f.SampleRate)
	}
	s := &Session{conn: conn, rate: f.SampleRate, returns: make(chan baichuan.TalkReturn, returnBacklog), closeAck: make(chan struct{})}
	go s.read()
	return s, nil
}

// Rate is the sample rate the camera agreed to take talk at.
func (s *Session) Rate() int { return s.rate }

// ErrClosed is Write after Close.
var ErrClosed = errors.New("talk: session closed")

// Write plays pcm, 16 bit mono at inRate, through the camera. Samples short
// of a whole block wait for the next call.
func (s *Session) Write(inRate int, pcm []int16) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	gain := s.gain
	if gain == 0 {
		gain = 1
	}
	if rmsOf(pcm) >= speechLevel {
		s.voiced.Store(time.Now().UnixNano())
	}
	pcm = s.lim.apply(pcm, gain, inRate)
	if s.camera != "" {
		noteTalker(s.camera, pcm, inRate, time.Now())
	}
	s.pending = s.rs.convert(s.pending, pcm, inRate, s.rate)
	for len(s.pending) >= adpcm.SamplesPerBlock {
		block := s.enc.EncodeBlock(s.pending[:adpcm.SamplesPerBlock])
		s.pending = s.pending[adpcm.SamplesPerBlock:]
		if err := s.conn.Talk(baichuan.TalkPacket(block)); err != nil {
			return fmt.Errorf("talk: send: %w", err)
		}
	}
	return nil
}

// Ping keeps the connection alive between bursts of speech. The camera
// sends nothing back during a talk session, and a connection that hears
// nothing for baichuan.DefaultIdleTimeout gives up on itself.
func (s *Session) Ping() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrClosed
	}
	return s.conn.Ping()
}

// Close sends what is left, padded to a block, and releases the camera.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if len(s.pending) > 0 {
		_ = s.conn.Talk(baichuan.TalkPacket(s.enc.EncodeBlock(s.pending)))
		s.pending = nil
	}
	// "talk close" is the message the Reolink app sends to end a session,
	// and the app waits for the camera's answer before it hangs up.
	// Hanging up at once left an RLC-833A refusing every later talk
	// session with 422 until it rebooted (#18), so wait for the answer,
	// briefly, before closing.
	if err := s.conn.RawChannelRequest(baichuan.MsgIDTalkClose); err == nil {
		t := time.NewTimer(talkCloseWait)
		select {
		case <-s.closeAck:
		case <-t.C:
		}
		t.Stop()
	}
	return s.conn.Close()
}

// talkCloseWait bounds the wait for a camera's answer to talk close.
var talkCloseWait = 2 * time.Second

// limitCeiling is the limiter's ceiling, -1 dBFS.
var limitCeiling = 32767 * math.Pow(10, -1.0/20)

// limitRelease is how quickly the limiter lets go after a peak.
const limitRelease = 50 * time.Millisecond

// limiter applies a gain and holds peaks at limitCeiling: it turns down at
// once when a sample would go over, and back up over limitRelease. Full
// scale overdrove an E1 Zoom's speaker (a tester, 10-29), and a gain on top
// of a loud voice would otherwise clip.
type limiter struct {
	env float64 // the current reduction, 1 for none; 0 before the first call
}

// apply returns pcm, at rate, times gain, limited. pcm itself is left alone.
func (l *limiter) apply(pcm []int16, gain float64, rate int) []int16 {
	if l.env == 0 {
		l.env = 1
	}
	if rate <= 0 {
		rate = 16000
	}
	release := 1 - math.Exp(-1/(limitRelease.Seconds()*float64(rate)))
	out := make([]int16, len(pcm))
	for i, x := range pcm {
		v := float64(x) * gain
		if a := math.Abs(v) * l.env; a > limitCeiling {
			l.env = limitCeiling / math.Abs(v)
		}
		out[i] = int16(math.Round(v * l.env))
		l.env += (1 - l.env) * release
	}
	return out
}

// resampler converts between sample rates by linear interpolation, carrying
// its position across calls so packet boundaries do not click. Going down
// in rate it first low-passes below the new rate's limit: without that,
// interpolation keeps every third sample of 48 kHz and everything between
// 8 and 24 kHz, the hiss of an "s", folds back into the camera's band as a
// whistle (a 10 kHz tone came out at full level as 6 kHz). Firefox ESR 140
// sends 48 kHz where Chrome resamples to 16 kHz itself (#55); with the
// filter both reach the camera alike.
type resampler struct {
	pos  float64 // position of the next output sample, in input samples, relative to last
	last int16   // the final sample of the previous call
	init bool

	lp lowpass
}

// lowpass is a windowed-sinc FIR, kept with the input it has not finished
// with so it runs across calls as over one stream.
type lowpass struct {
	inRate, outRate int
	taps            []float64
	hist            []float64 // the last len(taps)-1 input samples
}

// lowpassTaps is 16 taps per step of the ratio, plus one: 49 for 48 to
// 16 kHz, a millisecond of delay, and stopband well below -40 dB.
func lowpassTaps(inRate, outRate int) []float64 {
	ratio := int(math.Ceil(float64(inRate) / float64(outRate)))
	n := 16*ratio + 1
	// Cut at 90% of the new rate's Nyquist, so speech up to about 7 kHz
	// at 16 kHz is kept whole.
	fc := 0.45 * float64(outRate) / float64(inRate)
	taps := make([]float64, n)
	m := float64(n-1) / 2
	var sum float64
	for i := range taps {
		x := float64(i) - m
		v := 2 * fc
		if x != 0 {
			v = math.Sin(2*math.Pi*fc*x) / (math.Pi * x)
		}
		// Blackman window.
		w := 0.42 - 0.5*math.Cos(2*math.Pi*float64(i)/float64(n-1)) + 0.08*math.Cos(4*math.Pi*float64(i)/float64(n-1))
		taps[i] = v * w
		sum += taps[i]
	}
	for i := range taps {
		taps[i] /= sum
	}
	return taps
}

func (f *lowpass) apply(in []int16, inRate, outRate int) []int16 {
	if f.taps == nil || f.inRate != inRate || f.outRate != outRate {
		f.inRate, f.outRate = inRate, outRate
		f.taps = lowpassTaps(inRate, outRate)
		f.hist = make([]float64, len(f.taps)-1)
	}
	n := len(f.taps)
	buf := make([]float64, 0, len(f.hist)+len(in))
	buf = append(buf, f.hist...)
	for _, v := range in {
		buf = append(buf, float64(v))
	}
	out := make([]int16, len(in))
	for i := range in {
		var acc float64
		for k, t := range f.taps {
			acc += t * buf[i+n-1-k]
		}
		out[i] = int16(max(-32768, min(32767, math.Round(acc))))
	}
	copy(f.hist, buf[len(buf)-len(f.hist):])
	return out
}

// convert appends in, at inRate, to out at outRate.
func (r *resampler) convert(out, in []int16, inRate, outRate int) []int16 {
	if len(in) == 0 {
		return out
	}
	if inRate == outRate || inRate <= 0 {
		return append(out, in...)
	}
	if inRate > outRate {
		in = r.lp.apply(in, inRate, outRate)
	}
	if !r.init {
		r.last, r.init = in[0], true
	}
	step := float64(inRate) / float64(outRate)
	// Sample i of the virtual input is last for i == 0 and in[i-1] after it,
	// so interpolation can bridge from the previous call into this one.
	at := func(i int) float64 {
		if i == 0 {
			return float64(r.last)
		}
		return float64(in[i-1])
	}
	n := len(in)
	for r.pos < float64(n) {
		i := int(r.pos)
		frac := r.pos - float64(i)
		v := at(i)*(1-frac) + at(i+1)*frac
		out = append(out, int16(v))
		r.pos += step
	}
	r.pos -= float64(n)
	r.last = in[n-1]
	return out
}

func rmsOf(pcm []int16) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, x := range pcm {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum / float64(len(pcm)))
}
