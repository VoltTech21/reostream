package control

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/onvif"
)

// ptzOps is what the ONVIF backend asks of a camera. ptzConnOps is the
// real one, over the held PTZ connection; tests use a fake.
type ptzOps interface {
	control(ctx context.Context, cam Camera, cmd string, speed int) error
	box(ctx context.Context, cam Camera, x, y, w, h float64) error
	zoomTo(ctx context.Context, cam Camera, pos int) error
	preset(ctx context.Context, cam Camera, cmd string, id int, name string) error
	presets(ctx context.Context, cam Camera) ([]baichuan.Preset, error)
	removePreset(ctx context.Context, cam Camera, id int) error
	// position is pan and tilt in motor steps (-1 unknown) and the zoom.
	position(ctx context.Context, cam Camera) (pan, tilt, zoom int, err error)
}

// onvifBackend drives Reolink PTZ cameras for internal/onvif
// (docs/design/onvif-ptz.md).
type onvifBackend struct {
	s         *Server
	ops       ptzOps
	streamURL func(camera string) string

	// settle is how often a move is checked for having stopped, minMove
	// the shortest a move reads as MOVING (Frigate's calibration refuses
	// moves under 0.1 s), maxMove the longest.
	settle, minMove, maxMove time.Duration
	// quiet is how long the position must hold for a move to be over:
	// longer than the firmware's own reading of its motors, about once a
	// second on the 823A, so a camera still moving between two readings
	// is not taken for one that stopped.
	quiet time.Duration

	mu     sync.Mutex
	tracks map[string]*moveTrack
}

// moveTrack is one camera's move state, which GetStatus answers from.
type moveTrack struct {
	gen        int
	moving     bool
	continuous bool
	zooming    bool
	known      bool
	pan, tilt  int
	zoom       int
}

// ONVIFBackend is the cameras as internal/onvif sees them. streamURL is a
// camera's RTSP URL, for GetStreamUri. It starts reading the wired PTZ
// cameras' facts in the background, so Frigate finds them when it starts.
func (s *Server) ONVIFBackend(streamURL func(camera string) string) onvif.Backend {
	s.onvifOn.Store(true)
	b := newOnvifBackend(s, ptzConnOps{s}, streamURL)
	go b.learnFleet()
	return b
}

func newOnvifBackend(s *Server, ops ptzOps, streamURL func(string) string) *onvifBackend {
	return &onvifBackend{s: s, ops: ops, streamURL: streamURL,
		settle: 200 * time.Millisecond, minMove: 400 * time.Millisecond, maxMove: 10 * time.Second,
		quiet:  1500 * time.Millisecond,
		tracks: map[string]*moveTrack{}}
}

// learnFleet reads each wired camera's PTZ facts once, one at a time, and
// where it has a position, where it is now.
func (b *onvifBackend) learnFleet() {
	cams, err := b.s.fleet()
	if err != nil {
		return
	}
	for _, cam := range cams {
		if cam.Sleeps() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		conn, err := b.s.dial(ctx, cam)
		if err == nil {
			if f, err := b.s.learnPtzFacts(ctx, cam, conn); err != nil {
				log.Printf("onvif: %s: %v", cam.Name, err)
			} else if f.PanTilt || f.Zoom {
				log.Printf("onvif: %s: pan/tilt %v, zoom %v, 3D location %v, %d presets", cam.Name, f.PanTilt, f.Zoom, f.Location3D, len(f.Presets))
			}
			conn.Close()
			b.readPosition(ctx, cam)
		}
		cancel()
	}
}

// camera is the configured camera token names, with its facts.
func (b *onvifBackend) camera(token string) (Camera, ptzFacts, error) {
	f, ok := b.s.ptzFactsFor(token)
	if !ok || (!f.PanTilt && !f.Zoom) {
		return Camera{}, ptzFacts{}, onvif.ErrNoProfile
	}
	cam, err := b.s.byName(token)
	if err != nil {
		return Camera{}, ptzFacts{}, onvif.ErrNoProfile
	}
	return cam, f, nil
}

func (b *onvifBackend) Profiles() []onvif.Profile {
	cams, err := b.s.fleet()
	if err != nil {
		return nil
	}
	codecs := b.s.codecsByCamera()
	var out []onvif.Profile
	for _, cam := range cams {
		f, ok := b.s.ptzFactsFor(cam.Name)
		if !ok || (!f.PanTilt && !f.Zoom) {
			continue
		}
		enc := "H264"
		if strings.EqualFold(codecs[cam.Name]["main"], "h265") {
			enc = "H265"
		}
		out = append(out, onvif.Profile{
			Token: cam.Name, Name: cam.Name, Width: 1920, Height: 1080, Encoding: enc,
			PanTilt: f.PanTilt, Zoom: f.Zoom,
			FOV:          f.Location3D && f.PanTilt && !cam.Sleeps() && cam.Channel == 0,
			AbsoluteZoom: f.Zoom && f.ZoomMax > f.ZoomMin,
		})
	}
	return out
}

func (b *onvifBackend) StreamURI(token string) (string, error) {
	if _, _, err := b.camera(token); err != nil {
		return "", err
	}
	return b.streamURL(token), nil
}

// speed turns an ONVIF velocity, -1..1, into Reolink's 1..64.
func speed(v ...float64) int {
	m := 0.0
	for _, x := range v {
		m = math.Max(m, math.Abs(x))
	}
	s := int(math.Round(m * 64))
	return max(1, min(64, s))
}

// direction is the Baichuan move for a velocity; "" for none.
func direction(pan, tilt, zoom float64) string {
	const dead = 0.05
	switch {
	case zoom > dead:
		return "zoomInc"
	case zoom < -dead:
		return "zoomDec"
	}
	h, v := "", ""
	if pan > dead {
		h = "right"
	} else if pan < -dead {
		h = "left"
	}
	if tilt > dead {
		v = "up"
	} else if tilt < -dead {
		v = "down"
	}
	switch {
	case h != "" && v != "":
		return h + strings.ToUpper(v[:1]) + v[1:]
	case h != "":
		return h
	default:
		return v
	}
}

func (b *onvifBackend) Continuous(ctx context.Context, token string, pan, tilt, zoom float64) error {
	cam, _, err := b.camera(token)
	if err != nil {
		return err
	}
	cmd := direction(pan, tilt, zoom)
	if cmd == "" {
		return b.Stop(ctx, token)
	}
	if err := b.ops.control(ctx, cam, cmd, speed(pan, tilt, zoom)); err != nil {
		return err
	}
	b.mu.Lock()
	t := b.track(token)
	t.gen++
	t.moving, t.continuous, t.zooming = true, true, zoom != 0
	b.mu.Unlock()
	return nil
}

func (b *onvifBackend) Stop(ctx context.Context, token string) error {
	cam, _, err := b.camera(token)
	if err != nil {
		return err
	}
	if err := b.ops.control(ctx, cam, "stop", 0); err != nil {
		return err
	}
	b.begin(cam, false)
	return nil
}

// box is the 3D location box for a FOV move: centred exactly where
// Frigate wants the middle of the view. The firmware zooms by the box's
// larger side (the whole view keeps the zoom, smaller zooms in), takes a
// box that runs past the right or bottom edge, and refuses one that starts
// left of or above the picture: it acks it and logs "Invalid parameters"
// (the emulated 823A, 12-05). So on each side the box starts at the edge
// when it would start before it, shrinking to keep its centre; only a
// move both up and left then has no whole side, and zooms in.
func box(x, y, zoom float64) (bx, by, w, h float64) {
	size := 1.0
	if zoom > 0 {
		size = math.Max(0.05, 1-zoom)
	}
	side := func(c float64) (lo, n float64) {
		lo = c - size/2
		if lo < 0 {
			return 0, math.Max(0.01, 2*c)
		}
		return lo, size
	}
	bx, w = side(0.5 + x/2)
	by, h = side(0.5 - y/2)
	return bx, by, w, h
}

func (b *onvifBackend) Relative(ctx context.Context, token string, x, y, zoom float64) error {
	cam, f, err := b.camera(token)
	if err != nil {
		return err
	}
	if !f.Location3D {
		return fmt.Errorf("onvif: %s has no relative move", token)
	}
	// Where the zoom was, for a box that will zoom when no zoom was asked.
	bx, by, w, h := box(x, y, zoom)
	restore := -1
	if zoom == 0 && math.Max(w, h) < 1 && f.Zoom {
		if _, _, cur, err := b.ops.position(ctx, cam); err == nil {
			restore = cur
		}
	}
	if err := b.ops.box(ctx, cam, bx, by, w, h); err != nil {
		return err
	}
	if restore >= 0 {
		if err := b.ops.zoomTo(ctx, cam, restore); err != nil {
			return err
		}
	}
	if zoom < 0 && f.Zoom {
		_, _, cur, err := b.ops.position(ctx, cam)
		if err == nil {
			to := cur - int(math.Round(-zoom*float64(f.ZoomMax-f.ZoomMin)))
			if err := b.ops.zoomTo(ctx, cam, max(f.ZoomMin, to)); err != nil {
				return err
			}
		}
	}
	b.begin(cam, zoom != 0)
	return nil
}

func (b *onvifBackend) AbsoluteZoom(ctx context.Context, token string, z float64) error {
	cam, f, err := b.camera(token)
	if err != nil {
		return err
	}
	if !f.Zoom {
		return fmt.Errorf("onvif: %s has no zoom", token)
	}
	pos := f.ZoomMin + int(math.Round(z*float64(f.ZoomMax-f.ZoomMin)))
	if err := b.ops.zoomTo(ctx, cam, pos); err != nil {
		return err
	}
	b.begin(cam, true)
	return nil
}

func (b *onvifBackend) Presets(_ context.Context, token string) ([]onvif.Preset, error) {
	_, f, err := b.camera(token)
	if err != nil {
		return nil, err
	}
	out := make([]onvif.Preset, 0, len(f.Presets))
	for _, p := range f.Presets {
		out = append(out, onvif.Preset{Token: strconv.Itoa(p.ID), Name: p.Name})
	}
	return out, nil
}

// presetID is a preset token the camera has.
func presetID(f ptzFacts, token string) (int, error) {
	id, err := strconv.Atoi(token)
	if err != nil {
		return 0, onvif.ErrNoPreset
	}
	for _, p := range f.Presets {
		if p.ID == id {
			return id, nil
		}
	}
	return 0, onvif.ErrNoPreset
}

func (b *onvifBackend) GotoPreset(ctx context.Context, token, preset string) error {
	cam, f, err := b.camera(token)
	if err != nil {
		return err
	}
	id, err := presetID(f, preset)
	if err != nil {
		return err
	}
	if err := b.ops.preset(ctx, cam, "toPos", id, ""); err != nil {
		return err
	}
	b.begin(cam, true)
	return nil
}

func (b *onvifBackend) SetPreset(ctx context.Context, token, preset, name string) (string, error) {
	cam, f, err := b.camera(token)
	if err != nil {
		return "", err
	}
	id := -1
	if preset != "" {
		if id, err = strconv.Atoi(preset); err != nil || id < 0 || id > 255 {
			return "", onvif.ErrNoPreset
		}
	} else {
		used := map[int]bool{}
		for _, p := range f.Presets {
			used[p.ID] = true
		}
		for i := 0; i < 64; i++ {
			if !used[i] {
				id = i
				break
			}
		}
		if id < 0 {
			return "", fmt.Errorf("onvif: %s has no free preset", token)
		}
	}
	if name == "" {
		name = fmt.Sprintf("Preset %d", id)
	}
	if len(name) > 32 {
		name = name[:32]
	}
	if err := b.ops.preset(ctx, cam, "setPos", id, name); err != nil {
		return "", err
	}
	// The camera's list, read back, is the truth, except that it writes a
	// save in the background: read straight after, the list lacks the new
	// preset (the emulated 823A's did), so it is added whatever the read
	// says.
	if ps, err := b.ops.presets(ctx, cam); err == nil {
		f.Presets = ps
	}
	f.Presets = withPreset(f.Presets, baichuan.Preset{ID: id, Name: name})
	b.s.savePtzFacts(cam.Name, f)
	return strconv.Itoa(id), nil
}

func (b *onvifBackend) RemovePreset(ctx context.Context, token, preset string) error {
	cam, f, err := b.camera(token)
	if err != nil {
		return err
	}
	id, err := presetID(f, preset)
	if err != nil {
		return err
	}
	if err := b.ops.removePreset(ctx, cam, id); err != nil {
		return err
	}
	b.s.forgetPtzPreset(cam.Name, id)
	return nil
}

func (b *onvifBackend) Status(token string) (onvif.Status, error) {
	_, f, err := b.camera(token)
	if err != nil {
		return onvif.Status{}, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.track(token)
	var st onvif.Status
	if t.known {
		// Pan has 1600 steps a turn; tilt about 400 over its range (the
		// 823A, docs/design/onvif-ptz.md).
		if t.pan >= 0 {
			st.Pan = clampUnit(float64(t.pan)/1599*2 - 1)
		}
		if t.tilt >= 0 {
			st.Tilt = clampUnit(float64(t.tilt)/400*2 - 1)
		}
		if f.ZoomMax > f.ZoomMin {
			st.Zoom = math.Max(0, math.Min(1, float64(t.zoom-f.ZoomMin)/float64(f.ZoomMax-f.ZoomMin)))
		}
	}
	st.PanTiltMoving = t.moving
	st.ZoomMoving = t.moving && t.zooming
	return st, nil
}

func clampUnit(v float64) float64 { return math.Max(-1, math.Min(1, v)) }

// track is token's move state; b.mu held.
func (b *onvifBackend) track(token string) *moveTrack {
	t := b.tracks[token]
	if t == nil {
		t = &moveTrack{}
		b.tracks[token] = t
	}
	return t
}

// readPosition reads where cam is, for GetStatus.
func (b *onvifBackend) readPosition(ctx context.Context, cam Camera) bool {
	pan, tilt, zoom, err := b.ops.position(ctx, cam)
	if err != nil {
		return false
	}
	b.mu.Lock()
	t := b.track(cam.Name)
	t.known, t.pan, t.tilt, t.zoom = true, pan, tilt, zoom
	b.mu.Unlock()
	return true
}

// begin marks cam moving from now and watches its position until it
// stands still: unchanged for quiet, at least minMove after the move began.
// A camera that can't say where it is (no position, or -1) reads as
// moving for minMove plus a second.
func (b *onvifBackend) begin(cam Camera, zooming bool) {
	b.mu.Lock()
	t := b.track(cam.Name)
	t.gen++
	gen := t.gen
	t.moving, t.continuous, t.zooming = true, false, zooming
	b.mu.Unlock()

	go func() {
		start := time.Now()
		last := [3]int{math.MinInt, 0, 0}
		held := start
		for {
			time.Sleep(b.settle)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			pan, tilt, zoom, err := b.ops.position(ctx, cam)
			cancel()
			now := [3]int{pan, tilt, zoom}
			elapsed := time.Since(start)
			done := elapsed >= b.maxMove
			if err != nil || pan < 0 {
				done = done || elapsed >= b.minMove+time.Second
			} else if now != last {
				held = time.Now()
			} else if elapsed >= b.minMove && time.Since(held) >= b.quiet {
				done = true
			}
			last = now
			b.mu.Lock()
			if t.gen != gen {
				b.mu.Unlock()
				return
			}
			if err == nil {
				t.known, t.pan, t.tilt, t.zoom = true, pan, tilt, zoom
			}
			if done {
				t.moving, t.zooming = false, false
				b.mu.Unlock()
				return
			}
			b.mu.Unlock()
		}
	}()
}

// ptzConnOps is ptzOps over the camera's held PTZ connection.
type ptzConnOps struct{ s *Server }

func (o ptzConnOps) control(ctx context.Context, cam Camera, cmd string, speed int) error {
	return o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error { return c.PtzControl(ctx, cmd, speed) })
}

func (o ptzConnOps) box(ctx context.Context, cam Camera, x, y, w, h float64) error {
	return o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error { return c.Ptz3DLocation(ctx, x, y, w, h, 32) })
}

func (o ptzConnOps) zoomTo(ctx context.Context, cam Camera, pos int) error {
	return o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error { return c.PtzZoomTo(ctx, pos) })
}

func (o ptzConnOps) preset(ctx context.Context, cam Camera, cmd string, id int, name string) error {
	return o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error { return c.PtzPreset(ctx, cmd, id, name) })
}

func (o ptzConnOps) presets(ctx context.Context, cam Camera) (ps []baichuan.Preset, err error) {
	err = o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error {
		ps, _, err = c.PtzPresets(ctx)
		return err
	})
	return ps, err
}

func (o ptzConnOps) removePreset(ctx context.Context, cam Camera, id int) error {
	return o.s.removePresetCGI(ctx, cam, id)
}

func (o ptzConnOps) position(ctx context.Context, cam Camera) (pan, tilt, zoom int, err error) {
	err = o.s.withPtzConn(ctx, cam, func(c *baichuan.Conn) error {
		var err error
		if pan, tilt, err = c.PtzPosition(ctx); err != nil {
			pan, tilt = -1, -1
		}
		_, _, zoom, err = c.PtzZoomRange(ctx)
		return err
	})
	return pan, tilt, zoom, err
}

// withPreset is ps with p in it, replacing any preset with p's id.
func withPreset(ps []baichuan.Preset, p baichuan.Preset) []baichuan.Preset {
	out := make([]baichuan.Preset, 0, len(ps)+1)
	for _, x := range ps {
		if x.ID != p.ID {
			out = append(out, x)
		}
	}
	return append(out, p)
}
