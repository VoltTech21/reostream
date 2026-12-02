package stream

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakenvr"
	"github.com/VoltTech21/reostream/internal/hub"
)

func waitForChunk(t *testing.T, name string, ch <-chan []byte) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s: no frame reached the hub", name)
	}
}

// A TrackMix on an NVR's channel 1, with all four of its streams, as
// cam-19 runs: one connection, and four previews: zoom is the channel's own
// extern stream (#27), zoom_sub its mobileStream (#31).
func TestRunAllOfACamerasStreamsBehindAnNVROnOneConnection(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for _, st := range []string{"main", "sub", "zoom", "zoom_sub"} {
		h := hub.New(64)
		ch, cancelSub := h.Subscribe()
		defer cancelSub()
		go Run(ctx, Config{Name: "behind-nvr", Address: nvr.Addr(), Channel: 1, Stream: st}, h)
		waitForChunk(t, st, ch)
	}
	if n := nvr.Accepts(); n != 1 {
		t.Fatalf("recorder accepted %d connections for four streams, want 1", n)
	}
	want := map[fakenvr.Preview]bool{
		{Channel: 1, Stream: baichuan.StreamMain}:   true,
		{Channel: 1, Stream: baichuan.StreamSub}:    true,
		{Channel: 1, Stream: baichuan.StreamExtern}: true,
		{Channel: 1, Stream: baichuan.StreamMobile}: true,
	}
	got := nvr.Starts()
	if len(got) != len(want) {
		t.Fatalf("previews asked for = %v, want channel 1 main, sub, extern and mobile once each", got)
	}
	for _, p := range got {
		if !want[p] {
			t.Fatalf("previews asked for = %v, want channel 1 main, sub, extern and mobile once each", got)
		}
	}
}

// A TrackMix on a Home Hub's channel 3, as in #27: the zoom is channel 3's
// extern stream, as the Reolink app asks for it, zoom_sub channel 3's
// mobileStream (#31), and nothing is asked of channel 1, which is another
// camera there.
func TestRunZoomBehindARecorderIsTheChannelsOwnExtern(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, st := range []string{"zoom", "zoom_sub"} {
		h := hub.New(64)
		ch, cancelSub := h.Subscribe()
		defer cancelSub()
		go Run(ctx, Config{Name: "hub-trackmix", Address: nvr.Addr(), Channel: 3, Stream: st}, h)
		waitForChunk(t, st, ch)
	}
	for _, p := range nvr.Starts() {
		if p.Channel != 3 || (p.Stream != baichuan.StreamExtern && p.Stream != baichuan.StreamMobile) {
			t.Fatalf("previews asked for = %v, want channel 3's extern and mobile only", nvr.Starts())
		}
	}
}

// A recorder that sends nothing for the second lens's mobileStream (a Home
// Hub may have none) is remembered: zoom_sub ends with the reason, and its
// next attempt reads the extern stream, the zoom picture, as before #31.
func TestZoomSubFallsBackToExternWithoutAMobileStream(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	nvr.NoMobileStream = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { zoomSubExtern.Delete("no-mobile") })

	err := Run(ctx, Config{Name: "no-mobile", Address: nvr.Addr(), Channel: 2, Stream: "zoom_sub", MediaTimeout: 300 * time.Millisecond}, hub.New(64))
	if err == nil || !strings.Contains(err.Error(), "mobileStream") {
		t.Fatalf("first attempt ended with %v, want the mobileStream reason", err)
	}
	h := hub.New(64)
	ch, cancelSub := h.Subscribe()
	defer cancelSub()
	go Run(ctx, Config{Name: "no-mobile", Address: nvr.Addr(), Channel: 2, Stream: "zoom_sub", MediaTimeout: 300 * time.Millisecond}, h)
	waitForChunk(t, "zoom_sub on extern", ch)
	starts := nvr.Starts()
	if last := starts[len(starts)-1]; last != (fakenvr.Preview{Channel: 2, Stream: baichuan.StreamExtern}) {
		t.Fatalf("second attempt asked for %v, want channel 2's extern", last)
	}
}

// A camera behind the recorder that stops sending fails its own stream's
// media watchdog and nothing else: the other camera keeps streaming on the
// same connection, and the dark one comes back on it too.
func TestRunOneDarkChannelBehindAnNVRLeavesTheOthers(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	lit := hub.New(64)
	litCh, cancelLit := lit.Subscribe()
	defer cancelLit()
	go Run(ctx, Config{Name: "lit", Address: nvr.Addr(), Channel: 2, Stream: "sub"}, lit)
	waitForChunk(t, "lit", litCh)

	nvr.Silence(3, true)
	darkDone := make(chan error, 1)
	go func() {
		darkDone <- Run(ctx, Config{Name: "dark", Address: nvr.Addr(), Channel: 3, Stream: "sub", MediaTimeout: 300 * time.Millisecond}, hub.New(64))
	}()
	select {
	case err := <-darkDone:
		if err == nil || ctx.Err() != nil {
			t.Fatalf("dark stream returned %v, want its media watchdog's error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("dark stream's watchdog never fired")
	}
	// Drain what queued up while the dark stream ran, then check the lit
	// one is still live.
	for len(litCh) > 0 {
		<-litCh
	}
	waitForChunk(t, "lit after the dark channel failed", litCh)

	nvr.Silence(3, false)
	back := hub.New(64)
	backCh, cancelBack := back.Subscribe()
	defer cancelBack()
	go Run(ctx, Config{Name: "dark", Address: nvr.Addr(), Channel: 3, Stream: "sub"}, back)
	waitForChunk(t, "dark once lit again", backCh)
	if n := nvr.Accepts(); n != 1 {
		t.Fatalf("recorder accepted %d connections, want 1", n)
	}
}

// With sharing turned off every stream dials its own connection again.
func TestRunRecorderSharingOff(t *testing.T) {
	SetRecorderSharing(0)
	defer SetRecorderSharing(baichuan.DefaultMaxPreviews)
	nvr := fakenvr.New(t, h265Fixture(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, st := range []string{"main", "sub"} {
		h := hub.New(64)
		ch, cancelSub := h.Subscribe()
		defer cancelSub()
		go Run(ctx, Config{Name: "unshared", Address: nvr.Addr(), Channel: 1, Stream: st}, h)
		waitForChunk(t, st, ch)
	}
	if n := nvr.Accepts(); n != 2 {
		t.Fatalf("recorder accepted %d connections, want 2", n)
	}
}

// A recorder that pauses a whole channel for a while (#31: an RLN36 paused
// channel 5 for about a minute) is not one without a Fluent stream once
// zoom_sub has had video from it: it stays on mobileStream.
func TestZoomSubKeepsAMobileStreamThatHasWorked(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { zoomSubExtern.Delete("paused"); zoomSubMobile.Delete("paused") })
	cfg := Config{Name: "paused", Address: nvr.Addr(), Channel: 5, Stream: "zoom_sub", MediaTimeout: 300 * time.Millisecond}

	h := hub.New(64)
	ch, cancelSub := h.Subscribe()
	defer cancelSub()
	first := make(chan error, 1)
	go func() { first <- Run(ctx, cfg, h) }()
	waitForChunk(t, "zoom_sub on mobile", ch)
	nvr.Silence(5, true)
	if err := <-first; err == nil || strings.Contains(err.Error(), "mobileStream") {
		t.Fatalf("paused channel ended zoom_sub with %v, want the plain no-video error", err)
	}
	// The next attempt, still in the pause, is not taken as no Fluent stream either.
	if err := Run(ctx, cfg, hub.New(64)); err == nil || strings.Contains(err.Error(), "mobileStream") {
		t.Fatalf("attempt during the pause ended with %v, want the plain no-video error", err)
	}
	if zoomSubOnExtern("paused") {
		t.Fatal("zoom_sub was moved to the zoom picture after its Fluent stream had worked")
	}
}

// zoom_sub falling back to the zoom picture while zoom is already reading
// it joins zoom's preview, and gets video from it (#31: it got none for 15
// hours while zoom streamed).
func TestZoomSubOnExternJoinsARunningZoom(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	nvr.NoMobileStream = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { zoomSubExtern.Delete("joiner") })

	zh := hub.New(64)
	zch, cancelZ := zh.Subscribe()
	defer cancelZ()
	go Run(ctx, Config{Name: "joiner", Address: nvr.Addr(), Channel: 5, Stream: "zoom"}, zh)
	waitForChunk(t, "zoom", zch)

	cfg := Config{Name: "joiner", Address: nvr.Addr(), Channel: 5, Stream: "zoom_sub", MediaTimeout: 300 * time.Millisecond}
	if err := Run(ctx, cfg, hub.New(64)); err == nil || !strings.Contains(err.Error(), "mobileStream") {
		t.Fatalf("first attempt ended with %v, want the mobileStream reason", err)
	}
	h := hub.New(64)
	ch, cancelSub := h.Subscribe()
	defer cancelSub()
	cfg.MediaTimeout = 3 * time.Second
	go Run(ctx, cfg, h)
	waitForChunk(t, "zoom_sub on zoom's extern", ch)
}

// The #31 log's sequence: a recorder without a Fluent stream pauses the
// channel while zoom and zoom_sub are both on it, and serves nothing for a
// request made while it is paused. Once the channel is back, zoom_sub,
// now on the zoom picture, comes back along with zoom.
func TestZoomSubOnExternComesBackAfterAPause(t *testing.T) {
	nvr := fakenvr.New(t, h265Fixture(t))
	nvr.NoMobileStream = true
	nvr.DeadIfAskedDark = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Cleanup(func() { zoomSubExtern.Delete("pause-both") })

	loop := func(st string, h *hub.Hub) {
		for ctx.Err() == nil {
			Run(ctx, Config{Name: "pause-both", Address: nvr.Addr(), Channel: 5, Stream: st, MediaTimeout: 300 * time.Millisecond}, h)
			time.Sleep(50 * time.Millisecond)
		}
	}
	zh := hub.New(64)
	zch, cancelZ := zh.Subscribe()
	defer cancelZ()
	go loop("zoom", zh)
	waitForChunk(t, "zoom", zch)

	sh := hub.New(64)
	sch, cancelS := sh.Subscribe()
	defer cancelS()
	nvr.Silence(5, true)
	go loop("zoom_sub", sh)
	time.Sleep(2 * time.Second)
	nvr.Silence(5, false)
	for len(zch) > 0 {
		<-zch
	}
	waitForChunk(t, "zoom after the pause", zch)
	for len(sch) > 0 {
		<-sch
	}
	waitForChunk(t, "zoom_sub after the pause", sch)
}
