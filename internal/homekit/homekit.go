// Package homekit puts reostream's cameras in Apple's Home app (#32): one
// bridge, named reostream unless the config says otherwise, with a camera
// accessory per wired camera, so the Home app pairs once for all of them.
//
// The HomeKit Accessory Protocol itself (pairing, the encrypted session,
// mDNS) is github.com/brutella/hap. This package decides what the bridge
// holds and answers the Home app's snapshot requests with the camera's own
// still.
package homekit

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/brutella/hap"
	"github.com/brutella/hap/accessory"
	"github.com/brutella/hap/characteristic"
	haplog "github.com/brutella/hap/log"
	"github.com/brutella/hap/rtp"
	"github.com/brutella/hap/service"
	"github.com/brutella/hap/tlv8"

	"github.com/VoltTech21/reostream/internal/config"
)

// DefaultPort is the HomeKit server's port when the config sets none. A
// fixed one, so a firewall rule written for it keeps working.
const DefaultPort = 51827

// Camera is one camera the bridge offers.
type Camera struct {
	Name  string
	Model string
	// Motion is a camera whose motion reaches reostream: its own alert
	// connection, or a motion_topic. Only it gets a motion sensor, since
	// one that can never trip says "no motion" when nobody knows.
	Motion bool
	// Doorbell is a camera that has reported a doorbell press: it gets a
	// Doorbell service, which makes it a video doorbell in the Home app.
	Doorbell bool
	// NoSpeaker is a camera that has said it has no speaker: it gets no
	// Speaker service, so the Home app shows it no talk button. The zero
	// value, a camera not heard from yet, keeps the button.
	NoSpeaker bool
}

// Options are what Run needs.
type Options struct {
	// Dir holds the pairing keys, the pairings, the setup code reostream
	// made and the accessory ids: <data>/homekit.
	Dir     string
	Name    string
	Port    int
	Pin     string
	Version string
	Cameras []Camera
	// Snap returns the camera's own still, stream "main" or "sub".
	Snap func(ctx context.Context, camera, stream string) ([]byte, error)
	// Feed is the camera's video for live view; nil offers stills only.
	Feed Feed
	// Talk opens a camera's speaker for the Home app's talk button; nil
	// leaves the button out.
	Talk Talker
	// TalkSound gives silence while a talk session is open on a camera;
	// nil plays the stream's sound throughout.
	TalkSound TalkSound
	// TalkReturn gives a camera's own sound during talk with the talker's
	// echo silenced, played in place of the stream's; nil, or a camera
	// that sends none, keeps the stream's sound faded by TalkSound.
	TalkReturn TalkReturn
}

// Bridge is a running HomeKit bridge.
type Bridge struct {
	opts    Options
	srv     *hap.Server
	pin     string
	setupID string
	byAid   map[uint64]string
	snaps   snapCache
	snapFor time.Duration
	live    []*liveCamera
	motion  map[string]*service.MotionSensor
	bells   map[string]*service.Doorbell
	alertMu sync.Mutex
	alerts  map[string]map[string]bool // camera -> the alert kinds on now
	// shown holds the cameras whose first still has gone out, logged once
	// so the log says the Home app is fetching without a line per tile.
	shown sync.Map
}

// snapAge is how long a still is handed out again rather than asking the
// camera: the Home app asks for every visible tile every few seconds.
const snapAge = 10 * time.Second

// New builds the bridge. Nothing listens until Run.
func New(opts Options) (*Bridge, error) {
	if opts.Name == "" {
		opts.Name = "reostream"
	}
	if opts.Port == 0 {
		opts.Port = DefaultPort
	}
	if err := os.MkdirAll(opts.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("homekit: %w", err)
	}
	pin, err := setupCode(opts.Dir, opts.Pin)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(opts.Cameras))
	for i, c := range opts.Cameras {
		names[i] = c.Name
	}
	sid, err := setupID(opts.Dir)
	if err != nil {
		return nil, err
	}
	aids, err := accessoryIDs(opts.Dir, names)
	if err != nil {
		return nil, err
	}

	bridge := accessory.NewBridge(accessory.Info{
		Name:         displayName(opts.Name),
		Manufacturer: "reostream",
		Model:        "Bridge",
		SerialNumber: "reostream",
		Firmware:     firmware(opts.Version),
	})
	bridge.Id = 1
	b := &Bridge{opts: opts, pin: pin, setupID: sid, byAid: map[uint64]string{}, snapFor: snapAge, motion: map[string]*service.MotionSensor{}, bells: map[string]*service.Doorbell{}}
	var cams []*accessory.A
	for _, c := range opts.Cameras {
		model := c.Model
		if model == "" {
			model = "Camera"
		}
		cam := accessory.NewCamera(accessory.Info{
			Name:         displayName(c.Name),
			Manufacturer: "Reolink",
			Model:        model,
			SerialNumber: c.Name,
			Firmware:     firmware(opts.Version),
		})
		cam.Id = aids[c.Name]
		if err := describeStreams(cam); err != nil {
			return nil, err
		}
		b.byAid[cam.Id] = c.Name
		b.live = append(b.live, attachLive(cam, c.Name, opts.Feed, opts.Talk, opts.TalkSound, opts.TalkReturn))
		// The Home app shows its talk button only for a camera with a
		// speaker service. Whether the camera has a speaker is known only
		// once a stream has connected, which may be after the bridge is
		// built, so a camera not heard from yet has one (the manager
		// builds the bridge again when it answers no; #67).
		// The Microphone service is the camera's own sound, which goes to
		// the phone; the Home app wants it beside the speaker before it
		// shows the talk button (12-01: with the speaker alone, no button).
		cam.AddS(service.NewMicrophone().S)
		if opts.Talk != nil && !c.NoSpeaker {
			cam.AddS(service.NewSpeaker().S)
		}
		// On the camera accessory itself, so the Home app ties the
		// sensor to the camera: its motion notifications carry the
		// camera's picture.
		if c.Doorbell {
			// Primary, so the Home app takes the accessory for a video
			// doorbell rather than a camera with a switch on it: with
			// the service alone, a press notified nothing (12-01).
			db := service.NewDoorbell()
			db.S.Primary = true
			cam.AddS(db.S)
			b.bells[c.Name] = db
		}
		if c.Motion {
			ms := service.NewMotionSensor()
			cam.AddS(ms.S)
			b.motion[c.Name] = ms
		}
		cams = append(cams, cam.A)
	}

	haplog.Info.SetOutput(prefixed{"homekit: "})
	haplog.Info.SetFlags(0)
	haplog.Info.SetPrefix("")
	srv, err := hap.NewServer(hap.NewFsStore(opts.Dir), bridge.A, cams...)
	if err != nil {
		return nil, fmt.Errorf("homekit: %w", err)
	}
	srv.Pin = pin
	srv.SetupId = sid
	srv.Addr = net.JoinHostPort("", strconv.Itoa(opts.Port))
	srv.ServeMux().HandleFunc("/resource", b.serveResource)
	b.srv = srv
	return b, nil
}

// Alert feeds the camera's motion sensor from the camera's own alerts:
// motion while the camera reports motion or any object. Some cameras send
// only objects (a pano reported vehicles and never plain motion, 12-01),
// so motion alone would leave their sensor dark. A camera the bridge does
// not hold is ignored.
func (b *Bridge) Alert(camera, kind string, on bool) {
	if db := b.bells[camera]; db != nil && kind == "visitor" && on {
		db.ProgrammableSwitchEvent.SetValue(characteristic.ProgrammableSwitchEventSinglePress)
	}
	ms := b.motion[camera]
	if ms == nil {
		return
	}
	b.alertMu.Lock()
	defer b.alertMu.Unlock()
	if b.alerts == nil {
		b.alerts = map[string]map[string]bool{}
	}
	if b.alerts[camera] == nil {
		b.alerts[camera] = map[string]bool{}
	}
	if on {
		b.alerts[camera][kind] = true
	} else {
		delete(b.alerts[camera], kind)
	}
	ms.MotionDetected.SetValue(len(b.alerts[camera]) > 0)
}

// holds reports whether camera is on the bridge.
func (b *Bridge) holds(camera string) bool {
	_, ok := b.camera(camera)
	return ok
}

// camera returns the camera named name as the bridge was built with it.
func (b *Bridge) camera(name string) (Camera, bool) {
	for _, c := range b.opts.Cameras {
		if c.Name == name {
			return c, true
		}
	}
	return Camera{}, false
}

// Pin is the setup code, as the Home app shows it: 123-45-678.
func (b *Bridge) Pin() string { return b.pin[:3] + "-" + b.pin[3:5] + "-" + b.pin[5:] }

// SetupURI is what the bridge's QR code holds.
func (b *Bridge) SetupURI() string { return setupURI(b.pin, b.setupID) }

// Paired reports whether a Home app has paired with the bridge.
func (b *Bridge) Paired() bool { return b.srv.IsPaired() }

// Run serves until ctx ends.
func (b *Bridge) Run(ctx context.Context) error {
	state := "not paired yet: in the Home app, Add Accessory, More options, and enter the code " + b.Pin()
	if b.Paired() {
		state = "paired"
	}
	log.Printf("homekit: bridge %q on port %d with %d cameras, %s", b.opts.Name, b.opts.Port, len(b.opts.Cameras), state)
	defer func() {
		for _, lc := range b.live {
			lc.stopAll()
		}
	}()
	err := b.srv.ListenAndServe(ctx)
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// describeStreams fills in what the camera can stream, which the Home app
// reads before it shows the camera at all: H.264, 16 kHz Opus, SRTP with
// AES-128.
func describeStreams(cam *accessory.Camera) error {
	sm := cam.StreamManagement1
	video, err := tlv8.Marshal(rtp.DefaultVideoStreamConfiguration())
	if err != nil {
		return err
	}
	// One offer, 16 kHz mono Opus: the cameras' own rate, so their sound
	// needs no resampling (see audio.go).
	audio, err := tlv8.Marshal(rtp.AudioStreamConfiguration{Codecs: []rtp.AudioCodecConfiguration{{
		Type:       rtp.AudioCodecType_Opus,
		Parameters: rtp.AudioCodecParameters{Channels: 1, Bitrate: rtp.AudioCodecBitrateVariable, Samplerate: rtp.AudioCodecSampleRate16Khz},
	}}})
	if err != nil {
		return err
	}
	crypto, err := tlv8.Marshal(rtp.NewConfiguration(rtp.CryptoSuite_AES_CM_128_HMAC_SHA1_80))
	if err != nil {
		return err
	}
	status, err := tlv8.Marshal(rtp.StreamingStatus{Status: rtp.StreamingStatusAvailable})
	if err != nil {
		return err
	}
	sm.SupportedVideoStreamConfiguration.SetValue(video)
	sm.SupportedAudioStreamConfiguration.SetValue(audio)
	sm.SupportedRTPConfiguration.SetValue(crypto)
	sm.StreamingStatus.SetValue(status)
	return nil
}

// resourceRequest is the Home app's snapshot request. aid is absent from
// older iOS, which asked only of a camera on its own.
type resourceRequest struct {
	Type   string `json:"resource-type"`
	Width  int    `json:"image-width"`
	Height int    `json:"image-height"`
	Aid    uint64 `json:"aid"`
}

func (b *Bridge) serveResource(w http.ResponseWriter, r *http.Request) {
	if !b.srv.IsAuthorized(r) {
		http.Error(w, "not paired", http.StatusForbidden)
		return
	}
	var req resourceRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil || req.Type != "image" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name, ok := b.byAid[req.Aid]
	if !ok {
		http.Error(w, "no such camera", http.StatusNotFound)
		return
	}
	// A tile is small; the sub stream's still is quicker and plenty. Only
	// a request wider than the sub stream gets the main one.
	stream := "sub"
	if req.Width > 1280 {
		stream = "main"
	}
	img, err := b.snap(r.Context(), name, stream)
	if err != nil {
		log.Printf("homekit: %s: snapshot: %v", name, err)
		http.Error(w, "no snapshot", http.StatusServiceUnavailable)
		return
	}
	if _, seen := b.shown.LoadOrStore(name, true); !seen {
		log.Printf("homekit: %s: first still sent to the Home app (%s, %d bytes)", name, stream, len(img))
	}
	w.Header().Set("Content-Type", "image/jpeg")
	w.Write(img)
}

type snapCache struct {
	mu sync.Mutex
	m  map[[2]string]cachedSnap
}

type cachedSnap struct {
	img []byte
	at  time.Time
}

func (b *Bridge) snap(ctx context.Context, name, stream string) ([]byte, error) {
	key := [2]string{name, stream}
	b.snaps.mu.Lock()
	c, ok := b.snaps.m[key]
	b.snaps.mu.Unlock()
	if ok && time.Since(c.at) < b.snapFor {
		return c.img, nil
	}
	if b.opts.Snap == nil {
		return nil, errors.New("no snapshot source")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	img, err := b.opts.Snap(ctx, name, stream)
	if err != nil {
		return nil, err
	}
	b.snaps.mu.Lock()
	if b.snaps.m == nil {
		b.snaps.m = map[[2]string]cachedSnap{}
	}
	b.snaps.m[key] = cachedSnap{img, time.Now()}
	b.snaps.mu.Unlock()
	return img, nil
}

// setupID is the bridge's four character setup id, made once and kept in
// dir: the QR code carries it, and the bridge's mDNS record carries a hash
// of it with the bridge's id, which is how a scanning phone finds it.
func setupID(dir string) (string, error) {
	path := filepath.Join(dir, "setup-id")
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) == 4 {
		return strings.TrimSpace(string(b)), nil
	}
	const chars = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	id := make([]byte, 4)
	for i := range id {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(chars))))
		if err != nil {
			return "", err
		}
		id[i] = chars[n.Int64()]
	}
	if err := os.WriteFile(path, id, 0o600); err != nil {
		return "", fmt.Errorf("homekit: %w", err)
	}
	return string(id), nil
}

// setupCode is the configured code, or the one reostream made the first
// time and kept in dir.
func setupCode(dir, configured string) (string, error) {
	if configured != "" {
		pin := strings.ReplaceAll(configured, "-", "")
		if !config.ValidHomeKitPin(pin) {
			return "", fmt.Errorf("homekit: pin %q is not a setup code HomeKit accepts", configured)
		}
		return pin, nil
	}
	path := filepath.Join(dir, "setup-code")
	if b, err := os.ReadFile(path); err == nil {
		if pin := strings.TrimSpace(string(b)); config.ValidHomeKitPin(pin) {
			return pin, nil
		}
	}
	for {
		n, err := rand.Int(rand.Reader, big.NewInt(100_000_000))
		if err != nil {
			return "", fmt.Errorf("homekit: setup code: %w", err)
		}
		pin := fmt.Sprintf("%08d", n.Int64())
		if !config.ValidHomeKitPin(pin) {
			continue
		}
		if err := os.WriteFile(path, []byte(pin+"\n"), 0o600); err != nil {
			return "", fmt.Errorf("homekit: %w", err)
		}
		return pin, nil
	}
}

// accessoryIDs gives each camera the id it had before, and a new camera the
// next free one. The Home app keys a camera's room and name by its id, so
// one that shifted when a camera was added would land as a different
// camera. 1 is the bridge.
func accessoryIDs(dir string, names []string) (map[string]uint64, error) {
	path := filepath.Join(dir, "accessory-ids.json")
	ids := map[string]uint64{}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &ids); err != nil {
			return nil, fmt.Errorf("homekit: %s: %w", path, err)
		}
	}
	next := uint64(2)
	for _, id := range ids {
		if id >= next {
			next = id + 1
		}
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	changed := false
	for _, n := range sorted {
		if _, ok := ids[n]; !ok {
			ids[n] = next
			next++
			changed = true
		}
	}
	if changed {
		b, _ := json.MarshalIndent(ids, "", "  ")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			return nil, fmt.Errorf("homekit: %w", err)
		}
	}
	return ids, nil
}

// displayName turns a camera name into one the Home app takes: since iOS 16
// it refuses names with characters other than letters, digits, spaces,
// apostrophes, hyphens and full stops, or that do not start and end with a
// letter or digit. front_door becomes "Front door".
func displayName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '\'' || r == '-' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune(' ')
		}
	}
	s := strings.Join(strings.Fields(b.String()), " ")
	s = strings.TrimFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if s == "" {
		return "Camera"
	}
	rs := []rune(s)
	rs[0] = unicode.ToUpper(rs[0])
	return string(rs)
}

// firmware is the version as HomeKit wants it, digits and dots: v0.2.13
// becomes 0.2.13, and a build with no version 0.0.0.
func firmware(v string) string {
	v = strings.TrimPrefix(v, "v")
	if i := strings.IndexFunc(v, func(r rune) bool { return r != '.' && (r < '0' || r > '9') }); i >= 0 {
		v = v[:i]
	}
	v = strings.Trim(v, ".")
	if v == "" {
		return "0.0.0"
	}
	return v
}

// prefixed sends hap's own log lines to reostream's log.
type prefixed struct{ prefix string }

func (p prefixed) Write(b []byte) (int, error) {
	log.Print(p.prefix + strings.TrimRight(string(b), "\n"))
	return len(b), nil
}
