package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"syscall"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/bcudp"
	"github.com/VoltTech21/reostream/internal/cgi"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/stream"
)

// serveProbe asks a camera what it is and renders the answer as a fragment
// meant to be swapped into the setup form in place, not a full page: it
// deliberately does not go through render and its layout.
func (s *Server) serveProbe(w http.ResponseWriter, r *http.Request) {
	probe := s.opts.Probe
	if probe == nil {
		probe = s.probeGuarded
	}
	ctx := r.Context()
	if !serviceSwitchAsked(r) {
		ctx = withoutServiceSwitch(ctx)
	}
	rep := probe(ctx, r.FormValue("address"), r.FormValue("username"), r.FormValue("password"))

	// The setup page asks for JSON and draws the stream checkboxes itself.
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		writeProbeJSON(w, rep)
		return
	}

	t, err := s.tmpl.Clone()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	t.Funcs(requestFuncs(r))
	if _, err := t.ParseFS(templateFS, "templates/probe.html"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if err := t.ExecuteTemplate(w, "probe", rep); err != nil {
		log.Printf("reostream: control: render probe: %v", err)
	}
}

// The add-camera form's "Turn on the web page ... and RTSP" box. A tester
// objected to the probe changing camera settings unasked, so it can be left
// unticked; it is ticked by default because reostream's settings and a
// second lens need those services, and it turns on nothing else. The form sends services=0 from a hidden
// field and services=1 from the box, so an unticked box is told apart from
// a caller that never heard of it (which keeps the old behavior: on).
type noServiceSwitchKey struct{}

func serviceSwitchAsked(r *http.Request) bool {
	_ = r.ParseForm()
	v := r.Form["services"]
	if len(v) == 0 {
		return true
	}
	for _, x := range v {
		if x == "1" {
			return true
		}
	}
	return false
}

// withoutServiceSwitch marks a probe that must leave the camera's services
// as they are.
func withoutServiceSwitch(ctx context.Context) context.Context {
	return context.WithValue(ctx, noServiceSwitchKey{}, true)
}

func serviceSwitchAllowed(ctx context.Context) bool {
	off, _ := ctx.Value(noServiceSwitchKey{}).(bool)
	return !off
}

// StreamReport is one stream this page asked a camera about, and what
// asking it established.
//
// There are three outcomes, not two, and conflating any pair of them is
// exactly the kind of misleading symptom this task exists to stop:
//   - present: Codec, Width and Height came back from the camera's own
//     media.
//   - Absent: the camera itself said so. On this path that is only ever
//     Support's noExternStream flag; nothing else here has an equivalent of
//     a config read's 405 for "this model does not have that", because
//     GetStreamInfo learns a stream's shape by opening it and reading real
//     media rather than by asking a config message (see GetStreamInfo's own
//     doc comment on why). Report Absent only where the wire actually says
//     so.
//   - Undetermined: asking failed for some other reason -- a timeout, a
//     held session, a stream this daemon is already using -- and Reason
//     says what. This is not the same as Absent: a working camera whose
//     main stream is merely busy must never be reported the same way as one
//     that genuinely lacks it, or an operator will go reconfigure a camera
//     that was fine.
type StreamReport struct {
	Name   string
	Codec  string
	Width  int
	Height int

	Absent       bool
	Undetermined bool
	Reason       string
	// Note says what a stream is when its picture was not read: the zoom
	// lens's streams are offered from the login reply alone (see
	// baichuan.DeviceInfo.SecondLens), and Codec is then empty.
	Note string
}

// CameraReport is what a camera answered when asked what it is. Err is a
// message for a person, not an error value: this is rendered, never
// inspected.
type CameraReport struct {
	Model   string
	Streams []StreamReport
	Err     string
	// ServicesOn names what the probe turned on because reostream needs it
	// (describeServices), "" when nothing was off.
	ServicesOn string
	// Channels is how many lenses the camera reports. More than one means a
	// dual-lens camera (a TrackMix, say): the streams above are the first
	// lens, and the second is the zoom stream when the camera answers for it.
	Channels int
	// Recorder is set when the device is a Reolink NVR or Home Hub rather
	// than a camera; RecorderCams is what it has on each channel, so the
	// page can offer them all under the recorder's one login.
	Recorder     bool
	RecorderCams []RecorderCam
	// DeviceName is the camera's own name (what the Reolink app shows), so
	// reostream can take it rather than inventing one.
	DeviceName string
	// OneConnection is set when the camera turned out to allow a single
	// connection, so only its main stream is offered (#44).
	OneConnection bool
	// SharedStreams is set when, on that one connection, a stream besides
	// main sent its picture too, so the camera is added with
	// one_connection and those streams.
	SharedStreams bool
	// NotReolink is set when whatever answered on the port replied in
	// something other than Reolink's protocol: a Google speaker or a
	// dashcam can have port 9000 open too.
	NotReolink bool
}

// RecorderCam is one camera on an NVR or Home Hub channel.
type RecorderCam struct {
	Channel int
	Name    string
	Online  bool
	// Added is set by the search when the config already has this
	// channel, so the page shows it without a box to add it twice.
	Added bool
}

// recorderCams asks an NVR or Home Hub, over its HTTP API, which channels
// have a camera. It reports false when addr is not a recorder at all: a
// camera answers GetDevInfo with type IPC and has no GetChannelstatus.
func recorderCams(ctx context.Context, addr, user, pass string) ([]RecorderCam, bool) {
	c, err := cgi.DialContext(ctx, addr, user, pass)
	if err != nil {
		return nil, false
	}
	value, _, _, err := c.Get(ctx, "GetDevInfo", 0)
	if err != nil {
		return nil, false
	}
	var dev struct {
		DevInfo struct{ Type, ExactType string } `json:"DevInfo"`
	}
	if json.Unmarshal(value, &dev) != nil {
		return nil, false
	}
	kind := strings.ToLower(dev.DevInfo.Type + " " + dev.DevInfo.ExactType)
	if !strings.Contains(kind, "nvr") && !strings.Contains(kind, "hub") && !strings.Contains(kind, "base") {
		return nil, false
	}
	value, _, _, err = c.Get(ctx, "GetChannelstatus", 0)
	if err != nil {
		return nil, true
	}
	var st struct {
		Status []struct {
			Channel int    `json:"channel"`
			Name    string `json:"name"`
			Online  int    `json:"online"`
			UID     string `json:"uid"`
		} `json:"status"`
	}
	json.Unmarshal(value, &st)
	var out []RecorderCam
	for _, ch := range st.Status {
		// An empty channel has neither a name nor a UID.
		if ch.Name == "" && ch.UID == "" {
			continue
		}
		out = append(out, RecorderCam{Channel: ch.Channel, Name: ch.Name, Online: ch.Online != 0})
	}
	return out, true
}

// probeTimeout bounds one setup probe. A sweep is not being run here: one
// camera is asked what it is and then, for each stream it plausibly has,
// opened briefly to read its resolution and codec back from its own media
// (see baichuan.GetStreamInfo). That is up to four short connections, not
// one, so this is longer than any single one of them; a first-run user
// staring at a spinner still needs to be told it failed well short of
// reocam's ten minute sweep ceiling.
const probeTimeout = 40 * time.Second

// streamKinds maps the short names this page and its template use onto the
// wire's stream type strings.
var streamKinds = map[string]string{
	"main":   baichuan.StreamMain,
	"sub":    baichuan.StreamSub,
	"extern": baichuan.StreamExtern,
}

// probeGuarded is the real Probe: it refuses to dial an address already
// present in the daemon's own config, then delegates to probeCamera.
//
// This exists because probeCamera dials up to four real connections to
// whatever address an operator types (see GetStreamInfo's own doc comment
// on why it opens a fresh one per stream), and that address is not
// guaranteed to be unconfigured: an operator re-probing a camera that is
// already in the fleet is an expected use of this page, not a mistake. A
// camera permits one connection per stream, and this daemon's whole
// discipline is that an overlapping connection is the fault to prevent, not
// tolerate and recover from. Checking the daemon's own config before
// dialing is cheap; finding out the hard way, by contending with the
// supervisor's own connection and disturbing a live stream, is not.
func (s *Server) probeGuarded(ctx context.Context, addr, user, pass string) CameraReport {
	if msg, blocked := s.alreadyStreaming(addr); blocked {
		return CameraReport{Err: msg}
	}

	key := config.NormalizeAddr(addr)
	if !s.beginProbe(key) {
		return CameraReport{Err: fmt.Sprintf(
			"a probe of %q is already running; wait for it to finish before starting another. "+
				"Two probes at once would dial this camera twice concurrently, which is the same "+
				"one-session-per-stream hazard this page exists to avoid.", addr)}
	}
	defer s.endProbe(key)

	return probeCamera(ctx, addr, user, pass)
}

// beginProbe claims key for the duration of one probe, and reports whether
// the claim succeeded. alreadyStreaming only checks the daemon's own
// config, which says nothing about a second probe of a not-yet-configured
// address running concurrently with this one: two browser tabs, a
// double-clicked button, or a browser retry can each reach probeGuarded for
// the same address before either has returned. Nothing about an HTTP
// handler in Go serializes that on its own.
func (s *Server) beginProbe(key string) bool {
	s.inFlightMu.Lock()
	defer s.inFlightMu.Unlock()
	if s.inFlightProbes[key] {
		return false
	}
	s.inFlightProbes[key] = true
	return true
}

// endProbe releases a claim made by beginProbe.
func (s *Server) endProbe(key string) {
	s.inFlightMu.Lock()
	delete(s.inFlightProbes, key)
	s.inFlightMu.Unlock()
}

// alreadyStreaming reports whether addr belongs to a camera already present
// in the daemon's config, and if so, a message naming it and, where
// available, what the daemon currently thinks of its streams.
//
// The decision to block is config membership alone, deliberately not
// whether the supervisor currently reports that camera connected. It was
// briefly the latter, and that was wrong: a camera the supervisor reports
// disconnected is not a camera safe to probe, it is often the *most*
// dangerous one to. A held session the camera itself has not released is
// one of the more common reasons a stream sits reconnecting rather than
// connected, and the supervisor is between dials on a backoff timer that
// will fire again at a moment this handler cannot predict; a probe landing
// in that window does not avoid the supervisor's own connection attempt, it
// races it, and can just as easily be the second connection that trips the
// camera's own multi-minute lockout. Config membership carries no such
// timing hazard: it cannot change on a backoff clock, so blocking on it
// also closes down most of the window between this check and the dial in
// probeCamera, which live-state blocking left open.
//
// The known cost of this, taken deliberately: an operator can no longer use
// this page to probe a camera that is configured but currently down, which
// may be exactly when they want a diagnosis. A probe that can wedge a
// camera already in trouble is worse than a probe that declines to run
// against one.
//
// This can only answer as well as the daemon's own wiring allows: it needs
// a config file to map addr to a camera at all. Missing means the question
// genuinely cannot be answered here, so this reports "not blocked" rather
// than guessing; see the task-12 report for why that is not the same as the
// guard being pointless. Every real deployment (cmd/reostream) wires
// ConfigPath.
func (s *Server) alreadyStreaming(addr string) (msg string, blocked bool) {
	if s.opts.ConfigPath == "" {
		return "", false
	}
	cfg, err := config.LoadRaw(s.opts.ConfigPath)
	if err != nil {
		return "", false
	}

	want := config.NormalizeAddr(addr)
	var cam *config.Camera
	recorder := true
	for i := range cfg.Cameras {
		if config.NormalizeAddr(cfg.Cameras[i].Address) == want {
			if cam == nil {
				cam = &cfg.Cameras[i]
			}
			if cfg.Cameras[i].Channel == 0 {
				recorder = false
			}
		}
	}
	// An address only ever used with a channel is an NVR or Home Hub, and
	// probing a recorder opens no video (probeCamera lists its channels and
	// returns), so it cannot contend with the streams already running
	// through it. That is how a second camera on the same NVR gets added.
	// Channel 0 is a recorder's first camera too; the address's own word
	// at its last login settles it.
	if cam != nil && !recorder {
		// Only what the address said the last time anything here dialled
		// it: dialling now would be the second connection this guard is
		// here to prevent. Opening the camera's page once teaches it.
		s.recorderMu.Lock()
		recorder = s.recorders[want]
		s.recorderMu.Unlock()
	}
	if cam == nil || recorder {
		return "", false
	}

	return fmt.Sprintf("%q at this address is already configured. Not connecting again: "+
		"this camera allows only one session per stream, and a second connection risks "+
		"contending with, or triggering the same lockout as, whatever the daemon is already "+
		"doing with it (%s)",
		cam.Name, streamKnowledge(s.opts.Status, cam)), true
}

// streamKnowledge describes what the daemon currently believes about cam's
// streams, for the blocked message. This is informational only: unlike the
// block decision above, it plays no part in deciding whether to dial, so a
// nil StatusSource or an unrecognized stream just narrows what can be said,
// never what gets blocked.
func streamKnowledge(status StatusSource, cam *config.Camera) string {
	if status == nil {
		return "current status unknown: no status source is wired up"
	}
	stats := status.StreamStats()
	parts := make([]string, 0, len(cam.Streams))
	for _, stream := range cam.Streams {
		st, ok := stats[cam.Name+"/"+stream]
		if !ok {
			parts = append(parts, stream+": unknown")
			continue
		}
		parts = append(parts, stream+": "+streamState(st))
	}
	if len(parts) == 0 {
		return "no streams configured"
	}
	return strings.Join(parts, ", ")
}

// probeCamera asks a camera what it is, for the setup flow.
//
// Failures are translated rather than passed through. A wrong password on
// these cameras produces an empty login reply, which looks identical to a
// camera holding a dead session; reporting that verbatim sends a first time
// user looking at their network instead of at their password.
func probeCamera(ctx context.Context, addr, user, pass string) CameraReport {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	opts := baichuan.Options{Username: user, Password: pass}
	conn, err := baichuan.Dial(ctx, addr, opts)
	if err != nil {
		msg := describeDialError(err)
		if strings.Contains(err.Error(), "connection refused") {
			msg += batteryHint(ctx, addr)
		}
		return CameraReport{Err: msg, NotReolink: errors.Is(err, baichuan.ErrBadMagic) || errors.Is(err, baichuan.ErrShortHeader)}
	}
	defer conn.Close()

	// The support read only refines the probe: it names the channel count
	// and rules the extern stream out early. A camera whose answer does not
	// parse (an E1 Zoom on v3.0.0.2356 sent a truncated one) still has
	// streams worth finding, so carry on without it and only report it if
	// nothing else works either.
	sup, supErr := baichuan.GetSupport(ctx, conn)
	if supErr != nil {
		log.Printf("control: probe %s: support read: %v", addr, supErr)
	}

	rep := CameraReport{Model: modelName(conn, sup), Channels: sup.Support.ChannelNum}
	if msg, ok := baichuan.ConfigMessages["general"]; ok {
		nctx, ncancel := context.WithTimeout(ctx, 3*time.Second)
		if doc, status, err := baichuan.ReadConfig(nctx, conn, msg); err == nil && status == 200 {
			if v, ok := fieldValue(doc, "SystemGeneral/deviceName"); ok {
				rep.DeviceName = strings.TrimSpace(v)
			}
		}
		ncancel()
	}

	// An NVR or Home Hub: list its cameras instead of probing streams on
	// the recorder itself, whose channel 0 is just its first camera.
	if isRecorderConn(conn) {
		if cams, ok := recorderCams(ctx, addr, user, pass); ok {
			rep.Recorder, rep.RecorderCams = true, cams
			return rep
		}
	}

	// Turn on what reostream itself needs and the camera has off: its web
	// API (for the settings the media port has no message for) and, on a
	// camera with a second lens, RTSP, that lens's fallback. Nothing else:
	// the camera's other services are the user's. Reported so the user
	// knows it happened; skipped when the add-camera form's box was
	// unticked.
	if serviceSwitchAllowed(ctx) {
		svcCtx, svcCancel := context.WithTimeout(ctx, 3*time.Second)
		if on, err := conn.TurnOnNeeded(svcCtx, rep.Channels > 1 || secondLens(conn)); err != nil {
			log.Printf("control: probe %s: enable services: %v", addr, err)
		} else {
			rep.ServicesOn = describeServices(on)
		}
		svcCancel()
	}

	anyPresent := false
	var streamErrs []error
	for _, name := range []string{"main", "sub", "extern"} {
		if name == "extern" && !sup.HasExternStream() {
			// Support says outright that this model has no balanced
			// stream: the one positive absence signal available on this
			// path. Asking anyway would only wait out a timeout for an
			// answer already known.
			rep.Streams = append(rep.Streams, externAbsentReport())
			continue
		}
		info, err := streamInfo(ctx, addr, opts, streamKinds[name])
		sr := streamReport(name, info, err)
		if !sr.Undetermined {
			anyPresent = true
		}
		streamErrs = append(streamErrs, err)
		rep.Streams = append(rep.Streams, sr)
	}
	// Each stream above is read on a connection of its own, opened while
	// this probe's login is still up. A D800 V2 on firmware 3.1 allows one
	// connection at a time and resets every other one at negotiation, so
	// all of them failed and the camera could not be added, though main
	// alone works (#44). Close the login and read main by itself; if that
	// works, offer main only, since running sub or extern beside it would
	// be reset the same way.
	if !anyPresent && allRefused(streamErrs) {
		anyPresent = retryMainAlone(ctx, conn, addr, opts, &rep)
	}
	// A second lens (the TrackMix zoom): zoom and zoom_sub are offered,
	// ticked, whenever the login reply says the camera has one. They used
	// to be offered only when a zoom picture could be read here within 8 s,
	// and a TrackMix whose main stream slots were busy, or whose zoom
	// sends nothing over Baichuan with its RTSP still off, was added
	// without them; the only way to get them then was editing the config
	// (YseanY, TrackMix, 11-02). The picture is still read when it can be,
	// to show its size.
	if opts.Channel == 0 && opts.UID == "" && secondLens(conn) {
		zoom := StreamReport{Name: "zoom", Note: "zoom lens, full size (takes one of the camera's two main stream slots)"}
		zctx, zcancel := context.WithTimeout(ctx, 8*time.Second)
		if codec, w, h, err := stream.ZoomInfo(zctx, addr, opts.Username, opts.Password); err == nil {
			zoom.Codec, zoom.Width, zoom.Height = codec, w, h
		}
		zcancel()
		rep.Streams = append(rep.Streams, zoom,
			StreamReport{Name: "zoom_sub", Note: "zoom lens, small (896x512 on a TrackMix; for detection)"})
	}

	if !anyPresent {
		rep.Err = "logged in, but no stream on this camera could be confirmed (see detail below)"
		if supErr != nil {
			rep.Err += "; the support read also failed: " + supErr.Error()
		}
	}
	return rep
}

// retryMainAlone closes the probe's login and reads main by itself, for a
// camera that reset every stream read while the login was up. When main
// answers, it is offered and the camera's other streams are marked as not
// usable beside it. It reports whether main answered.
func retryMainAlone(ctx context.Context, login io.Closer, addr string, opts baichuan.Options, rep *CameraReport) bool {
	login.Close()
	for try := 0; try < 2; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Second):
			}
		}
		info, err := streamInfo(ctx, addr, opts, streamKinds["main"])
		if err != nil {
			continue
		}
		// The other streams are asked for beside main on one connection,
		// the way reostream will run them (one_connection): two cameras
		// tested on 11-30 served main and sub at full rate that way. One
		// that sends nothing there is left out, as before.
		var others []string
		for _, sr := range rep.Streams {
			if sr.Name != "main" && !sr.Absent {
				others = append(others, streamKinds[sr.Name])
			}
		}
		shared, sharedErrs := map[string]baichuan.StreamInfo{}, map[string]error{}
		if len(others) > 0 {
			shared, sharedErrs = sharedStreamInfo(ctx, addr, opts, append([]string{streamKinds["main"]}, others...))
		}
		for i, sr := range rep.Streams {
			switch {
			case sr.Name == "main":
				rep.Streams[i] = streamReport("main", info, nil)
			case sr.Absent:
			case sharedErrs[streamKinds[sr.Name]] == nil && shared[streamKinds[sr.Name]].Codec != "":
				rep.Streams[i] = streamReport(sr.Name, shared[streamKinds[sr.Name]], nil)
				rep.SharedStreams = true
			default:
				rep.Streams[i] = StreamReport{Name: sr.Name, Undetermined: true, Reason: oneConnectionReason}
			}
		}
		rep.OneConnection = true
		return true
	}
	return false
}

// streamInfo is baichuan.GetStreamInfo, and sharedStreamInfo
// baichuan.SharedStreamInfo, vars so a test can play a camera that allows
// one connection.
var (
	streamInfo       = baichuan.GetStreamInfo
	sharedStreamInfo = baichuan.SharedStreamInfo
)

const oneConnectionReason = "this camera allows one connection at a time, and this stream sent nothing beside main on it"

// allRefused reports whether every stream read failed because the camera
// closed or reset the connection, the way a camera that already has its one
// connection answers another.
func allRefused(errs []error) bool {
	if len(errs) == 0 {
		return false
	}
	for _, err := range errs {
		if err == nil {
			continue
		}
		if !errors.Is(err, syscall.ECONNRESET) && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) &&
			!strings.Contains(err.Error(), "connection reset by peer") {
			return false
		}
	}
	return true
}

// streamReport turns one GetStreamInfo call's outcome into a StreamReport.
//
// A non-nil err is always Undetermined, never Absent: this path learns a
// stream's shape by opening it and reading real media, which has no
// equivalent of a config read's 405, so nothing here can tell "this model
// does not have this stream" apart from "timed out" or "another connection
// is already using it". Reason keeps the actual cause so a person can judge
// which case they are looking at, rather than this code guessing on their
// behalf and possibly guessing wrong.
func streamReport(name string, info baichuan.StreamInfo, err error) StreamReport {
	if err != nil {
		return StreamReport{Name: name, Undetermined: true, Reason: err.Error()}
	}
	return StreamReport{Name: name, Codec: info.Codec, Width: info.Width, Height: info.Height}
}

// externAbsentReport is the one case on this path with a real, wire-given
// absence signal: Support.noExternStream, established against real cameras
// in internal/baichuan/support.go.
func externAbsentReport() StreamReport {
	return StreamReport{
		Name: "extern", Absent: true,
		Reason: "camera reports no balanced stream (Support.noExternStream)",
	}
}

// modelName reports what a camera calls itself. No marketing model name
// ("RLC-810A" and similar) appears anywhere on the wire in this protocol:
// not in Support, and not in the DeviceInfo document a camera sends as its
// login reply (see internal/baichuan/deviceinfo.go). DeviceInfo's own device
// type and top resolution are real data, already in hand from login at no
// extra round trip, so they are what is reported rather than inventing a
// name the camera never sent.
func modelName(conn *baichuan.Conn, sup baichuan.Support) string {
	kind := "camera"
	res := ""
	if di, err := baichuan.ParseDeviceInfo(conn.DeviceInfo()); err == nil {
		if di.DeviceInfo.TypeInfo != "" {
			kind = di.DeviceInfo.TypeInfo
		}
		res = di.DeviceInfo.Resolution.Name
	}
	channels := sup.Support.ChannelNum
	switch {
	case res != "" && channels > 1:
		return fmt.Sprintf("%s, %s, %d channels", kind, res, channels)
	case res != "":
		return fmt.Sprintf("%s, %s", kind, res)
	default:
		return kind
	}
}

// batteryHint says when a refused address is a battery camera, which keeps
// port 9000 closed and answers only over UDP (tds04, Argus Pro, 10-30).
// The scan finds those and adds them with their UID; this form cannot.
func batteryHint(ctx context.Context, addr string) string {
	sctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	info, err := bcudp.Search(sctx, addr)
	if err != nil || info.UID == "" {
		return ""
	}
	return fmt.Sprintf(": it is a battery camera (UID %s), which keeps that port closed. Add it with its UID in the battery camera section below", info.UID)
}

// describeDialError turns a connection failure into something a first time
// user can act on. The 401 case is the one that matters most: it is the
// single most likely thing to be wrong on a first attempt, and its raw
// symptom, an empty login reply, names neither authentication nor the
// password.
func describeDialError(err error) string {
	switch {
	case errors.Is(err, baichuan.ErrUnauthorized):
		// A Reolink NVR or Home Hub that adds a camera on its own (its
		// "automatically add devices in LAN" switch) replaces that
		// camera's password with a random one it keeps to itself, so a
		// login that worked yesterday can fail with nothing typed wrong.
		msg := "wrong username or password"
		if s := err.Error(); strings.Contains(s, "tries left") {
			// An NVR says how many tries are left before it locks logins.
			msg += " (" + strings.TrimSuffix(s[strings.LastIndex(s, ", ")+2:], ")") + ")"
		}
		return msg + ": check them. If this camera was ever added to a Reolink NVR or Home Hub, it may have set its own password: add the camera through the NVR instead (its address and channel), or set a new password for it in the NVR"
	case errors.Is(err, baichuan.ErrLoginRefused):
		return "the camera refused the login without saying why. Some cameras do that for a minute or two after many logins in a row; wait a moment and try again"
	case strings.Contains(err.Error(), "connection refused"):
		return "nothing is listening on port 9000 at that address"
	case errors.Is(err, context.DeadlineExceeded):
		return "the camera did not answer in time: check the address, and that nothing else is holding its session"
	default:
		return err.Error()
	}
}

// probeJSON is /setup/probe's answer to the setup page: the streams that
// can be pulled, each with one line saying what it is, or an error.
type probeJSON struct {
	Error      string            `json:"error,omitempty"`
	Streams    []probeJSONStream `json:"streams"`
	ServicesOn string            `json:"services_on,omitempty"`
	Note       string            `json:"note,omitempty"`
	// OneConnection asks the setup page to add the camera with
	// one_connection = true.
	OneConnection bool `json:"one_connection,omitempty"`
}

type probeJSONStream struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

func writeProbeJSON(w http.ResponseWriter, rep CameraReport) {
	out := probeJSON{Streams: []probeJSONStream{}, ServicesOn: rep.ServicesOn}
	if rep.OneConnection {
		out.OneConnection = true
		out.Note = "This camera allows one connection at a time, so only main is offered."
		if rep.SharedStreams {
			out.Note = "This camera allows one connection at a time, so all of its streams will share that one connection. Other things that open a connection of their own, like its settings pages and alerts, can't reach it while it streams."
		}
	}
	var skipped []string
	for _, st := range rep.Streams {
		switch {
		case st.Absent:
			continue
		case st.Undetermined:
			skipped = append(skipped, st.Name+": "+st.Reason)
			continue
		}
		detail := fmt.Sprintf("%dx%d %s", st.Width, st.Height, st.Codec)
		if st.Codec == "" {
			detail = st.Note
		}
		if strings.EqualFold(st.Codec, "hevc") || strings.EqualFold(st.Codec, "h265") {
			detail += " · browsers cannot play this one"
		}
		out.Streams = append(out.Streams, probeJSONStream{Name: st.Name, Detail: detail})
	}
	if len(out.Streams) == 0 {
		out.Error = rep.Err
		if out.Error == "" {
			out.Error = "the camera answered but offered no stream this daemon could read"
		}
		if len(skipped) > 0 {
			out.Error += " (" + strings.Join(skipped, "; ") + ")"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(out); err != nil {
		log.Printf("reostream: control: encode probe: %v", err)
	}
}
