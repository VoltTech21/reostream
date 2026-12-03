package rtsp

import (
	"math"
	"sync"
	"sync/atomic"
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

// While someone talks through the camera the Opus path, read only by live
// players, goes quiet, and its sound comes back after (#64).
func TestTheOpusPathFadesOutWhileSomeoneTalks(t *testing.T) {
	var aac []baichuan.Frame
	for _, f := range captureFrames(t) {
		if f.Kind == baichuan.FrameAAC {
			aac = append(aac, f)
		}
	}
	srv := New("127.0.0.1:8554")
	st := srv.AddOpus("cam_opus")
	var talking atomic.Bool
	st.SetMute(func([]int16, time.Time) bool { return talking.Load() })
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

	// Unmuted, then muted, then unmuted again, a third of the fixture each.
	third := len(aac) / 3
	mark := make([]int, 3)
	for i, f := range aac {
		switch i {
		case third:
			talking.Store(true)
		case 2 * third:
			talking.Store(false)
		}
		if i == third || i == 2*third {
			mu.Lock()
			mark[i/third] = len(rms)
			mu.Unlock()
		}
		feed.Frame(f)
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	mean := func(xs []float64) float64 {
		var s float64
		for _, x := range xs {
			s += x
		}
		return s / float64(max(len(xs), 1))
	}
	// Skip the first packets after each change: the encoder's lookahead
	// and the fade itself.
	before := mean(rms[:mark[1]])
	during := mean(rms[mark[1]+4 : mark[2]])
	after := mean(rms[mark[2]+40:])
	t.Logf("RMS before %.0f, while talking %.0f, after %.0f", before, during, after)
	if before < 10 || after < before/3 {
		t.Fatalf("the sound did not come back: before %.0f, after %.0f", before, after)
	}
	if during > before/20 {
		t.Fatalf("still audible while talking: %.0f against %.0f", during, before)
	}
}
