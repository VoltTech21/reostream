package baichuan_test

import (
	"context"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakecam"
	"github.com/VoltTech21/reostream/internal/fakenvr"
)

func h265Capture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/h265_s2c.bin")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func openSub(t *testing.T, p *baichuan.Pool, addr string, channel int, stream string) *baichuan.Sub {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub, conn, err := p.Open(ctx, addr, baichuan.Options{Username: "admin"}, channel, stream)
	if err != nil {
		t.Fatalf("open channel %d %s: %v", channel, stream, err)
	}
	if conn != nil || sub == nil {
		t.Fatalf("open channel %d %s: got a connection of its own from a recorder", channel, stream)
	}
	t.Cleanup(func() { sub.Close() })
	return sub
}

// frames reads sub until it has decoded n video frames, failing on any
// message that belongs to another preview. It returns the kinds decoded,
// info packets included.
func frames(t *testing.T, sub *baichuan.Sub, channel int, stream string, n int) []baichuan.FrameKind {
	t.Helper()
	d := baichuan.NewDepacketizer()
	var kinds []baichuan.FrameKind
	video := 0
	timeout := time.After(10 * time.Second)
	for video < n {
		select {
		case m, ok := <-sub.Messages():
			if !ok {
				t.Fatalf("channel %d %s: closed after %d frames: %v", channel, stream, video, sub.Err())
			}
			if got := byte(m.Header.EncOffset); got != byte(channel) {
				t.Fatalf("channel %d %s: got a message for channel %d", channel, stream, got)
			}
			if got := byte(m.Header.EncOffset >> 8); got != baichuan.StreamID(stream) {
				t.Fatalf("channel %d %s: got a message for stream %d", channel, stream, got)
			}
			d.Write(m.Payload, m.StartsPacket)
			for {
				f, ok := d.Next()
				if !ok {
					break
				}
				kinds = append(kinds, f.Kind)
				if f.Kind == baichuan.FrameIFrame || f.Kind == baichuan.FramePFrame {
					video++
				}
			}
		case <-timeout:
			t.Fatalf("channel %d %s: only %d of %d frames", channel, stream, video, n)
		}
	}
	return kinds
}

func TestPoolRunsARecordersStreamsOnOneConnection(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	p.MaxPreviews = 8

	type want struct {
		channel int
		stream  string
	}
	streams := []want{
		{1, baichuan.StreamMain}, {1, baichuan.StreamSub}, {2, baichuan.StreamMain},
		{3, baichuan.StreamSub}, {4, baichuan.StreamExtern},
	}
	subs := make([]*baichuan.Sub, len(streams))
	for i, s := range streams {
		subs[i] = openSub(t, p, nvr.Addr(), s.channel, s.stream)
	}
	var wg sync.WaitGroup
	for i, s := range streams {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frames(t, subs[i], s.channel, s.stream, 20)
		}()
	}
	wg.Wait()
	if n := nvr.Accepts(); n != 1 {
		t.Fatalf("recorder accepted %d connections for %d streams, want 1", n, len(streams))
	}
	if n := len(nvr.Starts()); n != len(streams) {
		t.Fatalf("recorder was asked for %d previews, want %d", n, len(streams))
	}
}

// Many streams starting at once, as they do when the daemon starts, must
// still wait for one login rather than each opening a connection.
func TestPoolStreamsStartingTogetherShareOneLogin(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	p.MaxPreviews = 8
	var wg sync.WaitGroup
	for ch := 0; ch < 8; ch++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			frames(t, openSub(t, p, nvr.Addr(), ch, baichuan.StreamSub), ch, baichuan.StreamSub, 5)
		}()
	}
	wg.Wait()
	if n := nvr.MaxOpen(); n != 1 {
		t.Fatalf("%d connections were open at once, want 1", n)
	}
}

func TestPoolOpensAnotherConnectionWhenOneIsFull(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	p.MaxPreviews = 2
	for ch := 0; ch < 5; ch++ {
		openSub(t, p, nvr.Addr(), ch, baichuan.StreamSub)
	}
	if n := p.Connections(); n != 3 {
		t.Fatalf("5 streams at 2 a connection used %d connections, want 3", n)
	}
	if n := nvr.Accepts(); n != 3 {
		t.Fatalf("recorder accepted %d connections, want 3", n)
	}
}

// Two readers of the same stream (a TrackMix's main and zoom behind an NVR)
// get one preview. The second, joining partway through, is handed the
// stream's picture size first and then starts at a packet, from which its
// own depacketizer finds a keyframe (#31: waiting for a message that opens
// with a keyframe can wait for good).
func TestPoolAsksForAStreamOnceAndJoinsAtAPacket(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	first := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	frames(t, first, 1, baichuan.StreamMain, 3)
	second := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)

	got := frames(t, second, 1, baichuan.StreamMain, 120)
	if got[0] != baichuan.FrameInfo {
		t.Errorf("joining reader's first packet = %v, want the info packet", got[0])
	}
	if !slices.Contains(got, baichuan.FrameIFrame) {
		t.Errorf("joining reader saw no keyframe in %d packets", len(got))
	}
	if n := len(nvr.Starts()); n != 1 {
		t.Fatalf("recorder was asked for the same stream %d times, want once", n)
	}
	// The first reader keeps going.
	frames(t, first, 1, baichuan.StreamMain, 5)
}

func TestPoolStopsAStreamWithItsLastReaderAndClosesWhenIdle(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	a := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	b := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	c := openSub(t, p, nvr.Addr(), 2, baichuan.StreamSub)

	a.Close()
	time.Sleep(50 * time.Millisecond)
	if n := len(nvr.Stops()); n != 0 {
		t.Fatalf("stream stopped with a reader still on it (%d stops)", n)
	}
	b.Close()
	waitFor(t, func() bool { return len(nvr.Stops()) == 1 }, "channel 1's stream to stop")
	frames(t, c, 2, baichuan.StreamSub, 5)
	if n := nvr.Open(); n != 1 {
		t.Fatalf("%d connections open with one stream left, want 1", n)
	}
	c.Close()
	waitFor(t, func() bool { return nvr.Open() == 0 }, "the idle connection to close")
	if n := p.Connections(); n != 0 {
		t.Fatalf("pool still holds %d connections", n)
	}
}

// A channel whose camera goes dark leaves the others streaming: its reader
// is free to give up and come back on the same connection.
func TestPoolOneChannelGoingDarkLeavesTheOthers(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	dark := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	lit := openSub(t, p, nvr.Addr(), 2, baichuan.StreamMain)
	frames(t, dark, 1, baichuan.StreamMain, 2)

	nvr.Silence(1, true)
	dark.Close() // what a stream's media watchdog does
	frames(t, lit, 2, baichuan.StreamMain, 10)
	nvr.Silence(1, false)
	again := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	frames(t, again, 1, baichuan.StreamMain, 5)
	if n := nvr.Accepts(); n != 1 {
		t.Fatalf("recorder accepted %d connections, want 1", n)
	}
}

// One reader that stops reading is dropped, rather than holding up every
// other camera on the connection.
func TestPoolDropsAStalledReader(t *testing.T) {
	defer baichuan.SetStallTimeout(100 * time.Millisecond)()
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	stalled := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	reading := openSub(t, p, nvr.Addr(), 2, baichuan.StreamMain)

	frames(t, reading, 2, baichuan.StreamMain, 600)
	waitFor(t, func() bool { return stalled.Err() != nil }, "the stalled reader to be dropped")
	for range stalled.Messages() {
	}
	if err := stalled.Err(); err != baichuan.ErrReaderStalled {
		t.Fatalf("stalled reader's error = %v", err)
	}
}

func TestPoolEndsEveryReaderWhenTheRecorderDrops(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	p := baichuan.NewPool()
	a := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	b := openSub(t, p, nvr.Addr(), 2, baichuan.StreamSub)
	frames(t, a, 1, baichuan.StreamMain, 2)
	nvr.DropAll()
	for _, s := range []*baichuan.Sub{a, b} {
		for range s.Messages() {
		}
		if s.Err() == nil {
			t.Fatal("reader ended with no error")
		}
	}
	again := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	frames(t, again, 1, baichuan.StreamMain, 2)
	if n := nvr.Accepts(); n != 2 {
		t.Fatalf("recorder accepted %d connections, want 2", n)
	}
}

// A camera on its own keeps one connection per stream.
func TestPoolGivesACameraOnItsOwnItsOwnConnection(t *testing.T) {
	cam := fakecam.New(t, h265Capture(t))
	p := baichuan.NewPool()
	for i := 0; i < 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		sub, conn, err := p.Open(ctx, cam.Addr(), baichuan.Options{Username: "admin"}, 0, baichuan.StreamMain)
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		if sub != nil || conn == nil {
			t.Fatal("a camera on its own was given a shared connection")
		}
		conn.Close()
	}
	if n := cam.Accepts(); n != 2 {
		t.Fatalf("camera accepted %d connections, want 2", n)
	}
}

func waitFor(t *testing.T, ok func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// #49: behind an RLN8-410, a camera that dropped and came back had its
// _sub path serve its main stream as well. The recorder had ended the
// preview when the camera dropped, so the reader's stop named a handle it
// no longer knew, and (as modelled here) it served that stop as a new
// main preview tagged with the stop's sub-stream offset. Messages must be
// matched to the request that asked for them, counter and all, so a
// preview nobody asked for reaches no one.
func TestPoolIgnoresAPreviewItDidNotAskFor(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	nvr.StopUnknownStartsMain = true
	p := baichuan.NewPool()
	// Another camera keeps the shared connection open throughout.
	other := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	sub := openSub(t, p, nvr.Addr(), 7, baichuan.StreamSub)
	frames(t, sub, 7, baichuan.StreamSub, 3)

	nvr.Forget(7)
	sub.Close()
	waitFor(t, func() bool { return len(nvr.Stops()) == 1 }, "the stop for channel 7")
	time.Sleep(20 * time.Millisecond)
	sub = openSub(t, p, nvr.Addr(), 7, baichuan.StreamSub)

	// The reader's own counter is the one its first keyframe-led run of
	// messages carries; until the first of those arrives the stray may
	// still get through (see Shared), after it never.
	var got []byte
	timeout := time.After(5 * time.Second)
	for n := 0; n < 200; n++ {
		select {
		case m := <-sub.Messages():
			got = append(got, byte(m.Header.EncOffset>>16))
		case <-timeout:
			t.Fatalf("only %d messages", n)
		}
	}
	own := got[len(got)-1]
	first := -1
	for i, c := range got {
		if c == own {
			first = i
			break
		}
	}
	for i := first; i < len(got); i++ {
		if got[i] != own {
			t.Fatalf("message %d of 200 came from another preview (counter %d, ours %d), after ours had started", i, got[i], own)
		}
	}
	if first > 5 {
		t.Fatalf("%d stray messages before the reader's own preview started", first)
	}
	frames(t, other, 1, baichuan.StreamMain, 3)
}

// The counter echo that #49's fix relies on is proven on a camera; a
// recorder or hub that echoes something else there must still stream.
func TestPoolStreamsFromARecorderThatDoesNotEchoTheCounter(t *testing.T) {
	nvr := fakenvr.New(t, h265Capture(t))
	nvr.NoCounterEcho = true
	p := baichuan.NewPool()
	sub := openSub(t, p, nvr.Addr(), 3, baichuan.StreamSub)
	frames(t, sub, 3, baichuan.StreamSub, 5)
}

// #62: behind an RLN8-410, a channel went dark, and every retry while it
// was dark left a request at the recorder. When the channel came back the
// recorder served those old requests and answered the stream's current one
// with nothing but its status reply, so the stream dropped every frame as
// another preview's and stayed dark for hours, until a restart. Only a new
// connection gets the recorder to serve the request that is asked now.
func TestPoolReconnectsWhenTheRecorderServesOnlyAnOldRequest(t *testing.T) {
	defer baichuan.SetStrayReset(300 * time.Millisecond)()
	nvr := fakenvr.New(t, h265Capture(t))
	nvr.StuckAfterDark = true
	p := baichuan.NewPool()
	other := openSub(t, p, nvr.Addr(), 1, baichuan.StreamMain)
	sub := openSub(t, p, nvr.Addr(), 3, baichuan.StreamMain)
	frames(t, sub, 3, baichuan.StreamMain, 3)

	// The channel goes dark; the stream gives up and retries twice.
	nvr.Silence(3, true)
	sub.Close()
	sub = openSub(t, p, nvr.Addr(), 3, baichuan.StreamMain)
	sub.Close()
	sub = openSub(t, p, nvr.Addr(), 3, baichuan.StreamMain)
	// The status reply to that last request comes in before the channel
	// does, as it did on the recorder: the request was hours old by then.
	time.Sleep(50 * time.Millisecond)
	nvr.Silence(3, false)

	// The connection is dropped, ending every stream on it, so each can
	// start again on a new one.
	ended := func(r *baichuan.Sub, what string) {
		t.Helper()
		timeout := time.After(5 * time.Second)
		for open := true; open; {
			select {
			case _, open = <-r.Messages():
			case <-timeout:
				t.Fatal(what)
			}
		}
	}
	ended(sub, "the stream is still waiting on a connection where the recorder serves only an old request")
	ended(other, "the other stream on that connection did not end with it")

	sub = openSub(t, p, nvr.Addr(), 3, baichuan.StreamMain)
	frames(t, sub, 3, baichuan.StreamMain, 3)
	if got := nvr.Accepts(); got != 2 {
		t.Fatalf("%d connections to the recorder, want 2", got)
	}
}

// #31: extern, zoom and zoom_sub behind a recorder are one preview, and
// each stream gives up and rejoins it on its own clock, so one is always
// holding it. A recorder that never serves a request made while the
// channel was dark then left them all on that request for good: a reader
// rejoining a preview with nothing of its own for staleRejoin asks for it
// again, for everyone on it.
func TestPoolAsksAgainForAStalePreviewOthersAreHolding(t *testing.T) {
	defer baichuan.SetStaleRejoin(200 * time.Millisecond)()
	nvr := fakenvr.New(t, h265Capture(t))
	nvr.DeadIfAskedDark = true
	p := baichuan.NewPool()
	nvr.Silence(3, true)
	holder := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern)
	time.Sleep(50 * time.Millisecond)
	nvr.Silence(3, false)

	// Too soon: the request may simply not be answered yet.
	early := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern)
	early.Close()
	if got := len(nvr.Starts()); got != 1 {
		t.Fatalf("%d requests, want the first one only", got)
	}
	time.Sleep(250 * time.Millisecond)
	rejoined := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern)
	frames(t, rejoined, 3, baichuan.StreamExtern, 3)
	frames(t, holder, 3, baichuan.StreamExtern, 3)
	if got := len(nvr.Starts()); got != 2 {
		t.Fatalf("%d requests, want the stale one asked again once", got)
	}
	if got := nvr.Accepts(); got != 1 {
		t.Fatalf("%d connections, want the one", got)
	}
}

// #44: a camera that allows one connection has all its streams on one,
// though it answers as a camera; without one_connection each stream still
// gets its own connection, as every camera on its own always has.
func TestPoolSharesOneConnectionForACameraThatAllowsOne(t *testing.T) {
	cam := fakenvr.New(t, h265Capture(t))
	cam.AsCamera = true
	p := baichuan.NewPool()
	opts := baichuan.Options{Username: "admin", OneConnection: true}
	var subs []*baichuan.Sub
	for _, st := range []string{baichuan.StreamMain, baichuan.StreamSub} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		sub, conn, err := p.Open(ctx, cam.Addr(), opts, 0, st)
		cancel()
		if err != nil || conn != nil || sub == nil {
			t.Fatalf("%s: sub %v conn %v err %v, want a reader on a shared connection", st, sub != nil, conn != nil, err)
		}
		t.Cleanup(func() { sub.Close() })
		subs = append(subs, sub)
	}
	frames(t, subs[0], 0, baichuan.StreamMain, 5)
	frames(t, subs[1], 0, baichuan.StreamSub, 5)
	if got := cam.Accepts(); got != 1 {
		t.Fatalf("%d connections to the camera, want 1", got)
	}

	plain := fakenvr.New(t, h265Capture(t))
	plain.AsCamera = true
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sub, conn, err := p.Open(ctx, plain.Addr(), baichuan.Options{Username: "admin"}, 0, baichuan.StreamMain)
	if err != nil || sub != nil || conn == nil {
		t.Fatalf("without one_connection: sub %v conn %v err %v, want a connection of its own", sub != nil, conn != nil, err)
	}
	conn.Close()
}

// The settings page on a camera that allows one connection asks its
// questions on the connection the streams already hold: a second login is
// reset by the camera (#44, D800 V2), so every setting was refused.
func TestPoolLendsAOneConnectionCamerasConnectionForSettings(t *testing.T) {
	cam := fakenvr.New(t, h265Capture(t))
	cam.AsCamera = true
	p := baichuan.NewPool()
	opts := baichuan.Options{Username: "admin", OneConnection: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if conn, err := p.Borrow(ctx, cam.Addr(), opts); err != baichuan.ErrNothingToBorrow || conn != nil {
		t.Fatalf("with nothing streaming: conn %v err %v, want ErrNothingToBorrow so the page dials as before", conn != nil, err)
	}

	sub, conn, err := p.Open(ctx, cam.Addr(), opts, 0, baichuan.StreamMain)
	if err != nil || conn != nil {
		t.Fatalf("open: conn %v err %v", conn != nil, err)
	}
	t.Cleanup(func() { sub.Close() })
	frames(t, sub, 0, baichuan.StreamMain, 3)

	for i := 0; i < 2; i++ {
		lent, err := p.Borrow(ctx, cam.Addr(), opts)
		if err != nil {
			t.Fatalf("borrow %d: %v", i, err)
		}
		if _, err := baichuan.GetSupport(ctx, lent); err != nil {
			t.Fatalf("borrow %d: support read on the lent connection: %v", i, err)
		}
		lent.Close()
	}
	// Closing what was lent leaves the stream running on the connection.
	frames(t, sub, 0, baichuan.StreamMain, 3)
	if got := cam.Accepts(); got != 1 {
		t.Fatalf("%d connections to the camera, want 1", got)
	}

	plain := fakenvr.New(t, h265Capture(t))
	plain.AsCamera = true
	if conn, err := p.Borrow(ctx, plain.Addr(), baichuan.Options{Username: "admin"}); err != baichuan.ErrNothingToBorrow || conn != nil {
		t.Fatalf("without one_connection: conn %v err %v, want ErrNothingToBorrow", conn != nil, err)
	}
}
