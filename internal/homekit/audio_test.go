package homekit

import (
	"bytes"
	"math"
	"net"
	"os"
	"testing"
	"time"

	aac "github.com/arabian9ts/aac-go"
	"github.com/darui3018823/opus"
	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"

	"github.com/VoltTech21/reostream/internal/frames"
)

// tone returns n samples of a sine at hz.
func tone(rate, hz, n int) []int16 {
	pcm := make([]int16, n)
	for i := range pcm {
		pcm[i] = int16(8000 * math.Sin(2*math.Pi*float64(hz)*float64(i)/float64(rate)))
	}
	return pcm
}

// goertzel is the power of one frequency in pcm.
func goertzel(pcm []int16, rate, hz int) float64 {
	k := 2 * math.Cos(2*math.Pi*float64(hz)/float64(rate))
	var s1, s2 float64
	for _, x := range pcm {
		s1, s2 = float64(x)+k*s1-s2, s1
	}
	return s1*s1 + s2*s2 - k*s1*s2
}

// A camera's AAC (here 48 kHz, so the rate change runs too) comes out as
// 20 ms Opus packets over SRTP, paced on the RTP clock at 16 kHz, that
// decode back to the same tone.
func TestSoundIsTheCamerasAACAsOpus(t *testing.T) {
	enc, err := aac.NewEncoder(aac.Config{SampleRate: 48000, Channels: 1, Quality: 0.8})
	if err != nil {
		t.Fatal(err)
	}
	var adts []byte
	src := tone(48000, 440, 48000)
	for i := 0; i+1024 <= len(src); i += 1024 {
		b, err := enc.Encode(src[i : i+1024])
		if err != nil {
			t.Fatal(err)
		}
		adts = append(adts, b...)
	}

	ctrl, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer ctrl.Close()
	conn, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer conn.Close()
	key, salt := bytes.Repeat([]byte{3}, 16), bytes.Repeat([]byte{5}, 14)
	p := parseAudioParams(audioStart(110, 20))
	if !p.on || p.pt != 110 || p.ptimeMS != 20 {
		t.Fatalf("start command read as %+v", p)
	}
	out, err := newAudioOut(p, conn, ctrl.LocalAddr().(*net.UDPAddr), key, salt, 1234)
	if err != nil {
		t.Fatal(err)
	}
	defer out.close()
	// Fed in uneven pieces, as frames records may carry them.
	for i := 0; i < len(adts); i += 700 {
		if err := out.aac(adts[i:min(i+700, len(adts))], true); err != nil {
			t.Fatal(err)
		}
	}

	dec, _ := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	od, _ := opus.NewDecoder(audioRate, 1)
	var pcm []int16
	var lastTS uint32
	var firstAt time.Time
	got := 0
	buf := make([]byte, 1500)
	ctrl.SetReadDeadline(time.Now().Add(2 * time.Second))
	for {
		n, _, err := ctrl.ReadFromUDP(buf)
		if err != nil {
			break
		}
		if got == 0 {
			firstAt = time.Now()
		}
		plain, err := dec.DecryptRTP(nil, buf[:n], nil)
		if err != nil {
			t.Fatalf("packet %d does not decrypt: %v", got, err)
		}
		var pkt rtp.Packet
		if err := pkt.Unmarshal(plain); err != nil || pkt.PayloadType != 110 || pkt.SSRC != 1234 {
			t.Fatalf("packet %d: %+v %v", got, pkt.Header, err)
		}
		if got > 0 && pkt.Timestamp-lastTS != 320 {
			t.Fatalf("timestamp step %d, want 320 (20 ms at 16 kHz)", pkt.Timestamp-lastTS)
		}
		lastTS = pkt.Timestamp
		frame := make([]int16, 960)
		k, err := od.Decode(pkt.Payload, frame)
		if err != nil {
			t.Fatalf("packet %d is not Opus: %v", got, err)
		}
		pcm = append(pcm, frame[:k]...)
		got++
		if got == 45 {
			break
		}
	}
	if got < 45 {
		t.Fatalf("%d packets for a second of sound, want about 49", got)
	}
	// All of it was handed over at once, as a camera's burst would be; it
	// must leave paced, 20 ms apart, not in one go. (Under -race the encoder
	// runs slower than real time and the pacer catches up now and then, so
	// the span is short of 880 ms; a burst would be a few ms.)
	if span := time.Since(firstAt); span < 600*time.Millisecond {
		t.Fatalf("45 packets of 20 ms went out in %v: not paced", span)
	}
	// Skip the codecs' start-up and compare the tone with a note well away
	// from it.
	tail := pcm[len(pcm)/2:]
	if at, off := goertzel(tail, audioRate, 440), goertzel(tail, audioRate, 1000); at < 100*off {
		t.Fatalf("440 Hz power %.3g against %.3g at 1 kHz: the tone did not come through", at, off)
	}
}

// audioStart is the audio half of a start command: Opus, 16 kHz, packet
// time and payload type as given.
func audioStart(pt byte, ptime byte) []byte {
	var codec, rtpp, a tlvWriter
	codec.add(1, []byte{1})
	codec.add(2, []byte{0})
	codec.add(3, []byte{1})
	codec.add(4, []byte{ptime})
	rtpp.add(1, []byte{pt})
	rtpp.add(2, le32(99))
	rtpp.add(3, le16(24))
	a.add(1, []byte{codecOpus})
	a.add(2, codec.bytes())
	a.add(3, rtpp.bytes())
	return a.bytes()
}

// A start command asking for AAC-ELD, or none, gets no sound; one asking for
// a 30 ms packet, which is no Opus frame size, gets 20.
func TestAudioParams(t *testing.T) {
	var eld tlvWriter
	eld.add(1, []byte{2})
	if p := parseAudioParams(eld.bytes()); p.on || !p.eld {
		t.Fatalf("AAC-ELD read as %+v, want no sound and the reason", p)
	}
	if p := parseAudioParams(nil); p.on {
		t.Fatal("no audio taken as Opus")
	}
	if p := parseAudioParams(audioStart(110, 30)); p.ptimeMS != 20 {
		t.Fatalf("30 ms read as %d", p.ptimeMS)
	}
}

// BenchmarkSound is the whole sound path for one viewer, AAC in to SRTP
// Opus out, on a recording of a camera's frames feed (curl the
// /<camera>_sub.frames of a running reostream for a while) named by
// REOSTREAM_BENCH_FRAMES. Each op is one 20 ms packet, so ns/op over
// 20,000,000 is the share of one core a viewer costs. Skipped without a
// recording: none ships with the source, since it would be a camera's
// sound.
func BenchmarkSound(b *testing.B) {
	path := os.Getenv("REOSTREAM_BENCH_FRAMES")
	if path == "" {
		b.Skip("REOSTREAM_BENCH_FRAMES names no recording")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		b.Fatal(err)
	}
	var aacs [][]byte
	r := bytes.NewReader(data)
	for {
		rec, err := frames.ReadRecord(r)
		if err != nil {
			break
		}
		if rec.Kind == frames.KindAAC {
			aacs = append(aacs, rec.Payload)
		}
	}
	if len(aacs) == 0 {
		b.Fatal("no AAC in the recording")
	}
	conn, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer conn.Close()
	sink, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer sink.Close()
	out, err := newAudioOut(audioParams{on: true, pt: 110, ptimeMS: 20, bitrate: audioBitrate}, conn, sink.LocalAddr().(*net.UDPAddr), make([]byte, 16), make([]byte, 14), 1)
	if err != nil {
		b.Fatal(err)
	}
	defer out.close()
	// Packets are counted as made; the pacer is not what is measured.
	b.ResetTimer()
	made := 0
	for i := 0; made < b.N; i++ {
		before := out.ts
		if err := out.aac(aacs[i%len(aacs)], true); err != nil {
			b.Fatal(err)
		}
		made += int((out.ts - before) / uint32(out.frame))
		// Drain what the pacer would send, so its queue never fills.
		for len(out.queue) > 0 {
			<-out.queue
		}
	}
}

// While someone talks through the camera, a live view fades the stream's
// sound out, and once they stop fades it back in, with no jump.
func TestALiveViewIsSilentWhileSomeoneTalks(t *testing.T) {
	enc, _ := aac.NewEncoder(aac.Config{SampleRate: 48000, Channels: 1, Quality: 0.6})
	loud := tone(48000, 440, 1024*150)
	var frames [][]byte
	for i := 0; i+1024 <= len(loud); i += 1024 {
		if b, _ := enc.Encode(loud[i : i+1024]); len(b) > 0 {
			frames = append(frames, b)
		}
	}
	ctrl, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer ctrl.Close()
	conn, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer conn.Close()
	key, salt := bytes.Repeat([]byte{3}, 16), bytes.Repeat([]byte{5}, 14)
	out, _ := newAudioOut(audioParams{on: true, pt: 110, ptimeMS: 20, bitrate: audioBitrate}, conn, ctrl.LocalAddr().(*net.UDPAddr), key, salt, 7)
	defer out.close()

	// What the send loop does, frame by frame: the stream's sound keeps
	// flowing, faded out while talk's blocks keep coming.
	for i, f := range frames {
		out.muted = i >= 30 && i < 90 // frames of 21.3 ms: packets 32 to 96
		out.aac(f, true)
	}
	dec, _ := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	od, _ := opus.NewDecoder(audioRate, 1)
	var levels []float64
	buf := make([]byte, 1500)
	ctrl.SetReadDeadline(time.Now().Add(4 * time.Second))
	for {
		n, _, err := ctrl.ReadFromUDP(buf)
		if err != nil {
			break
		}
		plain, err := dec.DecryptRTP(nil, buf[:n], nil)
		if err != nil {
			continue
		}
		var p rtp.Packet
		p.Unmarshal(plain)
		pcm := make([]int16, 960)
		k, _ := od.Decode(p.Payload, pcm)
		s := 0.0
		for _, v := range pcm[:k] {
			s += float64(v) * float64(v)
		}
		levels = append(levels, math.Sqrt(s/float64(max(k, 1))))
	}
	if len(levels) < 140 {
		t.Fatalf("%d packets", len(levels))
	}
	peak := func(x []float64) float64 {
		m := 0.0
		for _, v := range x {
			m = max(m, v)
		}
		return m
	}
	loudBefore, quietDuring, loudAfter := peak(levels[5:28]), peak(levels[40:94]), peak(levels[len(levels)-10:])
	// Coming back, the level climbs: no packet near the end of the talk
	// stretch is already at full level.
	for i := 96; i < 106 && i < len(levels); i++ {
		if levels[i] > loudBefore*0.95 {
			t.Fatalf("packet %d already at %.0f of %.0f: the sound came back with a jump", i, levels[i], loudBefore)
		}
	}
	t.Logf("before %.0f, during talk %.0f, after %.0f", loudBefore, quietDuring, loudAfter)
	if quietDuring > loudBefore/10 || loudAfter < loudBefore/2 {
		t.Fatalf("before %.0f, during talk %.0f, after %.0f", loudBefore, quietDuring, loudAfter)
	}
}

// During talk the view plays the talk return in place of the stream's
// sound, and the stream's sound again after, with no jump at either change.
func TestALiveViewPlaysTheTalkReturnDuringTalk(t *testing.T) {
	enc, _ := aac.NewEncoder(aac.Config{SampleRate: 48000, Channels: 1, Quality: 0.6})
	quiet := tone(48000, 440, 1024*150)
	for i := range quiet {
		quiet[i] /= 8
	}
	var frames [][]byte
	for i := 0; i+1024 <= len(quiet); i += 1024 {
		if b, _ := enc.Encode(quiet[i : i+1024]); len(b) > 0 {
			frames = append(frames, b)
		}
	}
	ctrl, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer ctrl.Close()
	conn, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer conn.Close()
	key, salt := bytes.Repeat([]byte{3}, 16), bytes.Repeat([]byte{5}, 14)
	out, _ := newAudioOut(audioParams{on: true, pt: 110, ptimeMS: 20, bitrate: audioBitrate}, conn, ctrl.LocalAddr().(*net.UDPAddr), key, salt, 9)
	defer out.close()

	// Stream, then 40 talk return blocks of a loud 1 kHz tone (64 ms each),
	// then stream again.
	// Fed at about real time: the sender paces packets and drops sound
	// that arrives far ahead of them.
	ret := tone(audioRate, 1000, 1024)
	for _, f := range frames[:40] {
		out.aac(f, true)
		time.Sleep(15 * time.Millisecond)
	}
	for range 40 {
		out.addSource(true, ret, true)
		time.Sleep(50 * time.Millisecond)
	}
	for _, f := range frames[40:100] {
		out.aac(f, true)
		time.Sleep(15 * time.Millisecond)
	}
	dec, _ := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	od, _ := opus.NewDecoder(audioRate, 1)
	var levels []float64
	buf := make([]byte, 1500)
	ctrl.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		n, _, err := ctrl.ReadFromUDP(buf)
		if err != nil {
			break
		}
		plain, err := dec.DecryptRTP(nil, buf[:n], nil)
		if err != nil {
			continue
		}
		var p rtp.Packet
		p.Unmarshal(plain)
		pcm := make([]int16, 960)
		k, _ := od.Decode(p.Payload, pcm)
		s := 0.0
		for _, v := range pcm[:k] {
			s += float64(v) * float64(v)
		}
		levels = append(levels, math.Sqrt(s/float64(max(k, 1))))
	}
	// 40 frames of 21.3 ms, 40 blocks of 64 ms, 60 frames: about 43, 128
	// and 64 packets of 20 ms.
	if len(levels) < 220 {
		t.Fatalf("%d packets", len(levels))
	}
	mean := func(x []float64) float64 {
		s := 0.0
		for _, v := range x {
			s += v
		}
		return s / float64(len(x))
	}
	stream, talk, after := mean(levels[5:40]), mean(levels[60:160]), mean(levels[len(levels)-30:])
	t.Logf("stream %.0f, talk return %.0f, stream after %.0f", stream, talk, after)
	if talk < stream*4 || after > stream*2 || after < stream/2 {
		t.Fatalf("stream %.0f, talk return %.0f, stream after %.0f", stream, talk, after)
	}
	// The change into the talk return ramps up rather than jumping.
	if levels[43] > talk*0.8 {
		t.Fatalf("packet 43 at %.0f of %.0f: the talk return came in with a jump", levels[43], talk)
	}
}
