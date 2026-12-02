package rtsp

import (
	"time"

	aac "github.com/arabian9ts/aac-go"
	"github.com/darui3018823/opus"
	"github.com/pion/rtp"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"

	"github.com/VoltTech21/reostream/internal/pcm"
)

// An Opus path: <camera>_opus, the camera's sound alone, as Opus. Browsers'
// live view (WebRTC) plays Opus and not AAC, so a Frigate setup has had
// go2rtc run an ffmpeg process per camera (ffmpeg:<camera>#audio=opus) to
// turn the camera's AAC into it. This path does that inside reostream, in
// pure Go, and go2rtc takes it as a source in that line's place: it
// connects only when a viewer needs Opus, so the encoding runs only then.
//
// It is a path of its own rather than a second audio track on the
// camera's streams because ffmpeg, Frigate's recorder and detector, sets up
// every track it is offered: the encoding would run around the clock, and
// the recordings could change.

const (
	opusPT       = 111
	opusRate     = 16000 // what the cameras send, so no resampling
	opusClock    = 48000 // RFC 7587: the RTP clock is 48 kHz at any rate
	opusFrame    = opusRate / 50
	opusBitrate  = 32000
	opusResync   = 300 * time.Millisecond
	opusComplexy = 5
)

// opusState is an Opus path's encoder, alive while anyone reads it.
type opusState struct {
	dec    *aac.Decoder
	enc    *opus.Encoder
	pcm    []int16
	seq    uint16
	ts     uint32
	anchor time.Time // wall time of the packet stamped anchorTS
	anchTS uint32
	media  *description.Media
}

// AddOpus registers <camera>_opus, or returns it if the camera's other
// stream already did; each of the camera's streams feeds it through
// OpusFeed.
func (s *Server) AddOpus(path string) *Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.streams[path]; ok && st.opusOnly {
		return st
	}
	st := &Stream{srv: s.srv, opusOnly: true}
	s.streams[path] = st
	return st
}

// mainSoundFresh is how long the main stream's sound keeps the sub
// stream's off an Opus path.
const mainSoundFresh = 2 * time.Second

// OpusFeed is the sink one of the camera's streams feeds its Opus path
// through. Both main and sub may: main's sound is used while it comes, and
// sub's only while main has sent none for mainSoundFresh, so the path is
// never fed twice and a camera serving only sub still has one.
func (s *Stream) OpusFeed(main bool) *OpusFeed { return &OpusFeed{st: s, main: main} }

// OpusFeed implements stream.ConnectionSink for an Opus path.
type OpusFeed struct {
	st   *Stream
	main bool
}

func (f *OpusFeed) Connected() {}

func (f *OpusFeed) Frame(fr baichuan.Frame) {
	if fr.Kind != baichuan.FrameAAC {
		return
	}
	s := f.st
	s.mu.Lock()
	if f.main {
		s.opusMainAt = time.Now()
	} else if time.Since(s.opusMainAt) < mainSoundFresh {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	s.opusFrame(fr)
}

// opusFrame takes one of the camera's frames on an Opus path.
func (s *Stream) opusFrame(f baichuan.Frame) {
	if f.Kind != baichuan.FrameAAC {
		return
	}
	s.opusMu.Lock()
	defer s.opusMu.Unlock()
	if !s.Ready() {
		if err := s.initOpus(); err != nil {
			return
		}
	}
	if s.readerCount() == 0 {
		s.mu.Lock()
		s.opus.dec, s.opus.enc, s.opus.pcm = nil, nil, nil
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	o, ss := s.opus, s.ss
	s.mu.Unlock()
	if ss == nil {
		return
	}
	if o.enc == nil {
		dec, err := aac.NewDecoder()
		if err != nil {
			return
		}
		enc, err := opus.NewEncoder(opusRate, 1, opus.ApplicationAudio)
		if err != nil {
			return
		}
		enc.SetBitrate(opusBitrate)
		enc.SetComplexity(opusComplexy)
		enc.SetVBR(true)
		o.dec, o.enc = dec, enc
	}
	in, err := o.dec.Decode(f.Data)
	if err != nil || len(in) == 0 {
		return
	}
	if o.dec.Channels() == 2 {
		in = pcm.Mono(in)
	}
	if r := o.dec.SampleRate(); r > 0 && r != opusRate {
		in = pcm.Resample(in, r, opusRate)
	}
	o.pcm = append(o.pcm, in...)
	for len(o.pcm) >= opusFrame {
		payload, err := o.enc.Encode(o.pcm[:opusFrame], opusFrame)
		o.pcm = o.pcm[opusFrame:]
		if err != nil {
			continue
		}
		ts, ntp := o.stamp(time.Now())
		pkt := &rtp.Packet{
			Header:  rtp.Header{Version: 2, Marker: true, PayloadType: opusPT, SequenceNumber: o.seq, Timestamp: ts},
			Payload: payload,
		}
		o.seq++
		_ = ss.WritePacketRTPWithNTP(o.media, pkt, ntp)
	}
	if cap(o.pcm) > 8*opusFrame {
		o.pcm = append([]int16(nil), o.pcm...)
	}
}

// stamp gives the next packet's RTP time and the wall time it stands for.
// Packets advance 20 ms of the 48 kHz clock each, so a burst of the
// camera's frames stays evenly spaced. When the sample clock falls more
// than opusResync behind the wall clock (the camera's sound stopped, or no
// one read the path for a while), it is moved up to the wall clock, a
// forward jump a player takes as a gap. Never back: a clock that runs
// backwards is one ffmpeg and WebRTC players cannot follow.
func (o *opusState) stamp(now time.Time) (uint32, time.Time) {
	o.ts += opusClock / 50
	at := o.anchor.Add(time.Duration(o.ts-o.anchTS) * time.Second / opusClock)
	if o.anchor.IsZero() || now.Sub(at) > opusResync {
		o.ts = uint32(wallEpoch90(now) * opusClock / rtpClockHz)
		o.anchor, o.anchTS, at = now, o.ts, now
	}
	return o.ts, at
}

// initOpus describes the path as a single Opus track and brings it up.
func (s *Stream) initOpus() error {
	media := &description.Media{
		Type:    description.MediaTypeAudio,
		Formats: []format.Format{&format.Opus{PayloadTyp: opusPT, ChannelCount: 1}},
	}
	desc := &description.Session{Medias: []*description.Media{media}}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ready {
		return nil
	}
	o := &opusState{media: media, seq: uint16(time.Now().UnixNano())}
	if s.srv != nil {
		ss := &gortsplib.ServerStream{Server: s.srv, Desc: desc}
		if err := ss.Initialize(); err != nil {
			return err
		}
		primeRTPInfo(ss, media, o.seq, opusClock, wallEpoch90(s.wallNow()))
		s.ss = ss
	}
	s.desc, s.ready, s.opus = desc, true, o
	return nil
}
