package rtsp

import (
	"math"
	"sync"
	"testing"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/bluenviron/gortsplib/v5/pkg/format"
	"github.com/darui3018823/opus"
	"github.com/pion/rtp"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// During talk the Opus path plays the talk return in place of the stream's
// sound, and goes back to the stream when the return stops.
func TestTheOpusPathPlaysTheTalkReturnDuringTalk(t *testing.T) {
	var aac []baichuan.Frame
	for _, f := range captureFrames(t) {
		if f.Kind == baichuan.FrameAAC {
			aac = append(aac, f)
		}
	}
	srv := New("127.0.0.1:8554")
	st := srv.AddOpus("cam_opus")
	ret := make(chan []int16, 16)
	st.SetTalkReturn(func() (<-chan []int16, func()) { return ret, func() {} })
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	feed := st.OpusFeed(true)
	feed.Frame(aac[0])

	u, _ := base.ParseURL("rtsp://" + srv.Addr() + "/cam_opus")
	c := &gortsplib.Client{Scheme: u.Scheme, Host: u.Host}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	desc, _, err := c.Describe(u)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	dec, _ := opus.NewDecoder(16000, 1)
	var mu sync.Mutex
	var rms []float64
	c.OnPacketRTPAny(func(_ *description.Media, _ format.Format, p *rtp.Packet) {
		out := make([]int16, 1920)
		k, err := dec.Decode(p.Payload, out)
		if err != nil {
			return
		}
		var s float64
		for _, v := range out[:k] {
			s += float64(v) * float64(v)
		}
		mu.Lock()
		rms = append(rms, math.Sqrt(s/float64(max(k, 1))))
		mu.Unlock()
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	// A loud 1 kHz tone from the talk return, while the stream keeps
	// sending its own sound; then the return stops.
	tone := make([]int16, 1024)
	for i := range tone {
		tone[i] = int16(12000 * math.Sin(2*math.Pi*1000*float64(i)/16000))
	}
	mark := func() int { mu.Lock(); defer mu.Unlock(); return len(rms) }
	i := 0
	next := func() { feed.Frame(aac[i%len(aac)]); i++ }
	for range 20 {
		next()
		time.Sleep(10 * time.Millisecond)
	}
	m1 := mark()
	for range 30 { // about 2 s of talk
		ret <- append([]int16(nil), tone...)
		next()
		time.Sleep(64 * time.Millisecond)
	}
	m2 := mark()
	time.Sleep(returnFresh + 50*time.Millisecond)
	m3 := mark()
	for range 30 {
		next()
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	mean := func(xs []float64) float64 {
		var s float64
		for _, x := range xs {
			s += x
		}
		return s / float64(max(len(xs), 1))
	}
	stream, talk, back := mean(rms[:m1]), mean(rms[m1+5:m2]), mean(rms[m3+5:])
	t.Logf("RMS stream %.0f, during talk %.0f, after %.0f", stream, talk, back)
	if talk < 5000 {
		t.Fatalf("the talk return's tone did not come through: RMS %.0f", talk)
	}
	if back < stream/3 || back > 3000 {
		t.Fatalf("the stream's sound did not come back: RMS %.0f against %.0f before", back, stream)
	}
}
