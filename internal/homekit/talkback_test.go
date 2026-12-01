package homekit

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/darui3018823/opus"
	"github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

type fakeTalk struct {
	mu      sync.Mutex
	opened  int
	closed  int
	samples int
}

func (f *fakeTalk) Write(rate int, pcm []int16) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if rate != audioRate {
		panic("rate")
	}
	f.samples += len(pcm)
	return nil
}

func (f *fakeTalk) Close() error { f.mu.Lock(); f.closed++; f.mu.Unlock(); return nil }

func (f *fakeTalk) state() (int, int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.opened, f.closed, f.samples
}

// The phone's microphone, Opus over SRTP on the audio port, is played
// through the camera: silence opens nothing, speech opens the camera's talk
// session and reaches it, and quiet afterwards hangs up.
func TestTalkFromTheHomeAppReachesTheCamera(t *testing.T) {
	old := talkHangup
	talkHangup = 300 * time.Millisecond
	defer func() { talkHangup = old }()

	acc, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	phone, _ := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer phone.Close()
	key, salt := bytes.Repeat([]byte{8}, 16), bytes.Repeat([]byte{4}, 14)
	ft := &fakeTalk{}
	talk := func(ctx context.Context, camera string) (TalkSession, error) {
		ft.mu.Lock()
		ft.opened++
		ft.mu.Unlock()
		return ft, nil
	}
	done := make(chan struct{})
	go func() {
		readAudio(acc, net.IPv4(127, 0, 0, 1), key, salt, &linkStats{}, 1, "door", talk)
		close(done)
	}()

	enc, _ := opus.NewEncoder(audioRate, 1, opus.ApplicationVOIP)
	out, _ := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	seq := uint16(1)
	send := func(pcm []int16) {
		payload, err := enc.Encode(pcm, len(pcm))
		if err != nil {
			t.Fatal(err)
		}
		pkt := rtp.Packet{Header: rtp.Header{Version: 2, PayloadType: 110, SequenceNumber: seq, Timestamp: uint32(seq) * 320, SSRC: 42}, Payload: payload}
		seq++
		raw, _ := pkt.Marshal()
		b, _ := out.EncryptRTP(nil, raw, &pkt.Header)
		phone.WriteToUDP(b, acc.LocalAddr().(*net.UDPAddr))
		time.Sleep(20 * time.Millisecond)
	}
	silence := make([]int16, 320)
	for range 10 {
		send(silence)
	}
	if o, _, _ := ft.state(); o != 0 {
		t.Fatal("silence from the phone opened the camera's speaker")
	}
	speech := tone(audioRate, 300, 320*25)
	for i := 0; i < len(speech); i += 320 {
		send(speech[i : i+320])
	}
	if o, _, n := ft.state(); o != 1 || n < 320*10 {
		t.Fatalf("after half a second of speech: opened %d times, %d samples played", o, n)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, c, _ := ft.state(); c == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the camera's talk session stayed open after the speech stopped")
		}
		time.Sleep(50 * time.Millisecond)
	}
	acc.Close()
	<-done
}
