package homekit

import (
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"time"

	aac "github.com/arabian9ts/aac-go"
	"github.com/darui3018823/opus"
	"github.com/pion/rtcp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

// Sound in live view. The cameras send AAC-LC (16 kHz mono on the ones
// tested, 12-01) and HomeKit plays Opus or AAC-ELD, so reostream decodes the
// camera's AAC and encodes Opus, both in pure Go: aac-go (Apache-2.0) and
// darui3018823/opus (BSD-2), measured at under 2% of a core per stream. Only
// 16 kHz mono Opus is offered, the cameras' own rate, so nothing needs
// resampling unless a camera sends another rate. See
// docs/design/homekit-audio.md for the libraries weighed.

const (
	audioRate = 16000
	// audioBitrate is what the encoder aims for when the Home app names
	// none: plenty for speech at 16 kHz.
	audioBitrate = 24000
	// audioComplexity trades CPU for quality; 5 is the encoder's own
	// default and sounded the same as libopus.
	audioComplexity = 5
	codecOpus       = 3
)

// audioParams is the audio half of a start command.
type audioParams struct {
	on      bool
	eld     bool // asked for AAC-ELD, which reostream does not make
	pt      uint8
	ptimeMS int
	bitrate int // bits per second
}

// codecAACELD is what a Home app asks for when it added the cameras under
// v0.2.14, which offered it beside Opus. The Home app keeps a camera's
// sound choices from when it was added: re-reading the accessories after a
// bumped configuration number did not change them (12-01), adding the
// bridge again did.
const codecAACELD = 2

func parseAudioParams(b []byte) audioParams {
	a := parseTLV(b)
	if a.byte(1) != codecOpus {
		return audioParams{eld: a.byte(1) == codecAACELD}
	}
	codec := parseTLV(a.get(2))
	rtpp := parseTLV(a.get(3))
	p := audioParams{on: true, pt: rtpp.byte(1), ptimeMS: int(codec.byte(4)), bitrate: int(rtpp.u16(3)) * 1000}
	if p.pt == 0 {
		p.pt = 110
	}
	switch p.ptimeMS {
	case 20, 40, 60:
	default:
		// 30 ms is not an Opus frame size; 20 is what the Home app asks
		// for on Wi-Fi.
		p.ptimeMS = 20
	}
	if p.bitrate <= 0 || p.bitrate > 64000 {
		p.bitrate = audioBitrate
	}
	return p
}

// audioOut turns one session's AAC frames into SRTP Opus packets.
type audioOut struct {
	p       audioParams
	conn    *net.UDPConn
	peer    *net.UDPAddr
	srtp    *srtp.Context
	ssrc    uint32
	dec     *aac.Decoder
	enc     *opus.Encoder
	pcm     []int16
	frame   int
	seq     uint16
	ts      uint32
	packets atomic.Uint32
	octets  atomic.Uint32
	failed  bool

	// Pacing. The camera's sound comes in frames of 64 ms, often several
	// at once, and each becomes three or more Opus packets. Sent as they
	// are made, they reached an iPhone with 424 ms of jitter (12-01), which
	// the phone smooths with a deeper buffer, so more delay. So each
	// packet goes when it is due, from its own goroutine: start is when
	// the packet stamped startTS is sent, and the rest follow on the RTP
	// clock.
	queue   chan pacedPacket
	start   time.Time
	startTS uint32
	paced   bool
	done    chan struct{}
	// restarts counts the pacing clock starting over after the first
	// time: each may leave a small gap the phone has to cover.
	restarts int
	bad      int // camera frames that would not decode, each dropped

	// muted fades the sound out, quickly, while someone talks through the
	// camera, and back in slowly after; level is where the fade stands.
	muted bool
	level float64
}

func newAudioOut(p audioParams, conn *net.UDPConn, peer *net.UDPAddr, key, salt []byte, ssrc uint32) (*audioOut, error) {
	ctx, err := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return nil, err
	}
	dec, err := aac.NewDecoder()
	if err != nil {
		return nil, err
	}
	enc, err := opus.NewEncoder(audioRate, 1, opus.ApplicationVOIP)
	if err != nil {
		return nil, err
	}
	enc.SetBitrate(p.bitrate)
	enc.SetComplexity(audioComplexity)
	enc.SetVBR(true)
	a := &audioOut{
		p: p, conn: conn, peer: peer, srtp: ctx, ssrc: ssrc, dec: dec, enc: enc,
		frame: audioRate * p.ptimeMS / 1000, seq: uint16(randU32()), ts: randU32(),
		queue: make(chan pacedPacket, pacedQueue), done: make(chan struct{}),
		level: 1,
	}
	go a.pace()
	return a, nil
}

// The fade for talk: out over 20 ms, so the talker's voice never comes
// through; back in over 400 ms, so the camera's sound returns without a
// jump. Per sample at 16 kHz.
const (
	fadeOut = 1.0 / 320
	fadeIn  = 1.0 / 6400
)

const (
	// paceLead is how far ahead of now the first packet is due, so the
	// next camera frame arriving a little late does not leave a gap.
	paceLead = 60 * time.Millisecond
	// A packet more than paceLate behind or paceEarly ahead of its due
	// time starts the clock again: the camera's sound stopped and came
	// back, or its clock and ours have drifted apart.
	paceLate  = 100 * time.Millisecond
	paceEarly = 2 * time.Second
	// pacedQueue holds more than paceEarly of 20 ms packets.
	pacedQueue = 150
)

type pacedPacket struct {
	due  time.Time
	data []byte
	size int // Opus bytes, for the sender report
}

// close stops the pacer; packets still queued are dropped.
func (a *audioOut) close() { close(a.done) }

func (a *audioOut) pace() {
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		var p pacedPacket
		select {
		case <-a.done:
			return
		case p = <-a.queue:
		}
		if d := time.Until(p.due); d > 0 {
			t.Reset(d)
			select {
			case <-a.done:
				return
			case <-t.C:
			}
		}
		if _, err := a.conn.WriteToUDP(p.data, a.peer); err != nil {
			continue
		}
		a.packets.Add(1)
		a.octets.Add(uint32(p.size))
	}
}

// due is when the packet stamped ts should go.
func (a *audioOut) due(ts uint32) time.Time {
	now := time.Now()
	if !a.paced {
		a.paced, a.start, a.startTS = true, now.Add(paceLead), ts
	}
	at := a.start.Add(time.Duration(ts-a.startTS) * time.Second / audioRate)
	if at.Before(now.Add(-paceLate)) || at.After(now.Add(paceEarly)) {
		a.restarts++
		a.start, a.startTS = now, ts
		at = now
	}
	return at
}

// aac takes one ADTS frame from the camera and sends whatever whole Opus
// packets it completes. A frame that will not decode is dropped and the
// stream goes on; a camera whose sound cannot be decoded at all stops
// being tried, and says why once.
func (a *audioOut) aac(adts []byte, send bool) error {
	if a.failed {
		return nil
	}
	pcm, err := a.dec.Decode(adts)
	if err != nil {
		if errors.Is(err, aac.ErrUnsupported) {
			a.failed = true
			return fmt.Errorf("the camera's sound is in an AAC form reostream cannot decode: %w", err)
		}
		a.bad++
		return nil
	}
	if len(pcm) == 0 {
		return nil
	}
	if a.dec.Channels() == 2 {
		pcm = toMono(pcm)
	}
	if r := a.dec.SampleRate(); r != audioRate && r > 0 {
		pcm = resample(pcm, r, audioRate)
	}
	return a.addPCM(pcm, send)
}

// addPCM sends 16 kHz mono sound, the camera's stream decoded or the
// silence played during talk, as whole Opus packets.
func (a *audioOut) addPCM(pcm []int16, send bool) error {
	if a.muted || a.level < 1 {
		pcm = append([]int16(nil), pcm...)
		for i, v := range pcm {
			if a.muted {
				a.level = max(0, a.level-fadeOut)
			} else {
				a.level = min(1, a.level+fadeIn)
			}
			pcm[i] = int16(float64(v) * a.level)
		}
	}
	a.pcm = append(a.pcm, pcm...)
	for len(a.pcm) >= a.frame {
		chunk := a.pcm[:a.frame]
		if send {
			if err := a.sendFrame(chunk); err != nil {
				return err
			}
		}
		a.ts += uint32(a.frame)
		a.pcm = a.pcm[a.frame:]
	}
	// Keep the buffer's backing array from growing without end.
	if cap(a.pcm) > 8*a.frame {
		a.pcm = append([]int16(nil), a.pcm...)
	}
	return nil
}

func (a *audioOut) sendFrame(pcm []int16) error {
	packet, err := a.enc.Encode(pcm, len(pcm))
	if err != nil {
		return nil
	}
	pkt := pionrtp.Packet{
		Header: pionrtp.Header{
			Version: 2, Marker: true, PayloadType: a.p.pt,
			SequenceNumber: a.seq, Timestamp: a.ts, SSRC: a.ssrc,
		},
		Payload: packet,
	}
	a.seq++
	raw, err := pkt.Marshal()
	if err != nil {
		return nil
	}
	enc, err := a.srtp.EncryptRTP(nil, raw, &pkt.Header)
	if err != nil {
		return nil
	}
	select {
	case a.queue <- pacedPacket{due: a.due(a.ts), data: enc, size: len(packet)}:
	default:
		// Seconds behind already: drop this one and start the clock
		// again with the next.
		a.paced = false
	}
	return nil
}

func (a *audioOut) senderReport(ntp uint64) {
	sr := rtcp.SenderReport{SSRC: a.ssrc, NTPTime: ntp, RTPTime: a.ts, PacketCount: a.packets.Load(), OctetCount: a.octets.Load()}
	if raw, err := sr.Marshal(); err == nil {
		if enc, err := a.srtp.EncryptRTCP(nil, raw, nil); err == nil {
			a.conn.WriteToUDP(enc, a.peer)
		}
	}
}

func toMono(pcm []int16) []int16 {
	out := make([]int16, len(pcm)/2)
	for i := range out {
		out[i] = int16((int32(pcm[2*i]) + int32(pcm[2*i+1])) / 2)
	}
	return out
}

// resample changes the rate by linear interpolation. It is only for a
// camera whose sound is not 16 kHz, none so far; for speech going down it
// is rough but intelligible, and going up it is plain.
func resample(pcm []int16, from, to int) []int16 {
	if len(pcm) == 0 || from == to {
		return pcm
	}
	n := len(pcm) * to / from
	out := make([]int16, n)
	for i := range out {
		pos := float64(i) * float64(from) / float64(to)
		j := int(pos)
		if j+1 >= len(pcm) {
			out[i] = pcm[len(pcm)-1]
			continue
		}
		f := pos - float64(j)
		out[i] = int16(float64(pcm[j])*(1-f) + float64(pcm[j+1])*f)
	}
	return out
}
