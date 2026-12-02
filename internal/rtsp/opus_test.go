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

// A camera's Opus path plays its sound as one Opus track a WebRTC viewer can
// take as is: 20 ms packets on the 48 kHz RTP clock that decode to the
// camera's sound. Main and sub both feed it, and main's sound alone is used.
func TestTheOpusPathCarriesTheCamerasSoundOnce(t *testing.T) {
	var aac []baichuan.Frame
	for _, f := range captureFrames(t) {
		if f.Kind == baichuan.FrameAAC {
			aac = append(aac, f)
		}
	}
	if len(aac) < 10 {
		t.Fatalf("only %d AAC frames in the fixture", len(aac))
	}
	srv := New("127.0.0.1:8554")
	st := srv.AddOpus("cam_opus")
	if srv.AddOpus("cam_opus") != st {
		t.Fatal("the second stream got an Opus path of its own")
	}
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	main, sub := st.OpusFeed(true), st.OpusFeed(false)
	main.Frame(aac[0])
	if !st.Ready() {
		t.Fatal("not ready after the first AAC frame")
	}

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
	if len(desc.Medias) != 1 || desc.Medias[0].Type != description.MediaTypeAudio {
		t.Fatalf("medias %v, want one audio track", desc.Medias)
	}
	if _, ok := desc.Medias[0].Formats[0].(*format.Opus); !ok {
		t.Fatalf("format %T, want Opus", desc.Medias[0].Formats[0])
	}
	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var pkts []*rtp.Packet
	c.OnPacketRTPAny(func(_ *description.Media, _ format.Format, p *rtp.Packet) {
		mu.Lock()
		pkts = append(pkts, p)
		mu.Unlock()
	})
	if _, err := c.Play(nil); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)

	// Both streams send the same sound, as a camera's main and sub do.
	var wg sync.WaitGroup
	for _, feed := range []*OpusFeed{main, sub} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, f := range aac {
				feed.Frame(f)
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	time.Sleep(300 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	// 1024 samples a frame at the fixture's rate, cut into 20 ms packets.
	dec, _ := opus.NewDecoder(16000, 1)
	sum, n := 0.0, 0
	for i, p := range pkts {
		if i > 0 && p.Timestamp-pkts[i-1].Timestamp != 960 {
			t.Fatalf("packet %d: timestamp step %d, want 960", i, p.Timestamp-pkts[i-1].Timestamp)
		}
		out := make([]int16, 1920)
		k, err := dec.Decode(p.Payload, out)
		if err != nil {
			t.Fatalf("packet %d is not Opus: %v", i, err)
		}
		for _, v := range out[:k] {
			sum += float64(v) * float64(v)
			n++
		}
	}
	want := len(aac) * 1024 * 50 / 16000
	if len(pkts) < want/2 || len(pkts) > want*3/2 {
		t.Fatalf("%d packets for %d frames, want about %d: fed twice, or not at all", len(pkts), len(aac), want)
	}
	if rms := math.Sqrt(sum / float64(max(n, 1))); rms < 10 {
		t.Fatalf("the sound decodes to silence (RMS %.1f)", rms)
	}
}
