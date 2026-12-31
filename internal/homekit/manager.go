package homekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
)

// ManagerOptions are what the bridge needs beyond the config.
type ManagerOptions struct {
	Dir     string
	Version string
	Snap    func(ctx context.Context, camera, stream string) ([]byte, error)
	// Subscribe reads one camera stream's access units in process, as
	// Feed does for a camera; nil offers stills only.
	Subscribe func(camera, stream string) (records <-chan []byte, cancel func(), ok bool)
	// Talk opens a camera's speaker; nil leaves the Home app's talk
	// button out.
	Talk Talker
	// TalkSound gives silence while a talk session is open on a camera.
	TalkSound TalkSound
	// TalkReturn gives a camera's own sound during talk, echo removed.
	TalkReturn TalkReturn
}

// Manager runs the bridge the config asks for, and builds it again when
// the [homekit] section or the cameras it holds change, so the page's
// changes apply without a restart.
type Manager struct {
	opts ManagerOptions

	// op runs one Apply, Reset or Stop at a time, through the wait for the
	// old bridge to let go of its port; mu guards the fields for the
	// moments they are read or set.
	op     sync.Mutex
	mu     sync.Mutex
	key    string
	cfg    *config.Config
	bridge *Bridge
	// bells are the cameras that have reported a doorbell press, kept in
	// Dir as doorbells.json: nothing in the config or the camera's login
	// says which cameras are doorbells.
	bells map[string]bool
	// speakers are the cameras' own answers to whether they have a
	// speaker, from the Support block each stream connection reads, kept
	// in Dir as speakers.json so a camera that is down when the bridge
	// starts keeps its last answer. nil until read from the file.
	speakers map[string]bool
	// respeak is the rebuild waiting for more speaker answers.
	respeak *time.Timer
	cancel  context.CancelFunc
	done    chan struct{}
	lastErr string
}

func NewManager(opts ManagerOptions) *Manager { return &Manager{opts: opts} }

// Status is what the page shows.
type Status struct {
	On       bool
	Name     string
	Port     int
	Code     string // 123-45-678
	SetupURI string // what the QR code holds
	Paired   bool
	Cameras  []string
	Err      string
}

// Apply follows cfg: starts, rebuilds or stops the bridge. It returns
// once the old bridge has let go of its port.
func (m *Manager) Apply(cfg *config.Config) error {
	key := managerKey(cfg)
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	same := key == m.key && (key == "" || m.bridge != nil)
	m.mu.Unlock()
	if same {
		return nil
	}
	m.stop()
	m.mu.Lock()
	m.key, m.cfg = key, cfg
	m.mu.Unlock()
	if key == "" {
		return nil
	}
	return m.start()
}

// managerKey is everything the bridge is built from; "" is off.
func managerKey(cfg *config.Config) string {
	if cfg == nil || cfg.HomeKit == nil {
		return ""
	}
	type cam struct {
		Name, Stream string
		Motion       bool
	}
	var cams []cam
	for _, c := range cfg.Cameras {
		if inHomeKit(c) {
			cams = append(cams, cam{c.Name, strings.Join(liveStreams(c), ","), reportsMotion(c)})
		}
	}
	b, _ := json.Marshal(struct {
		HK   config.HomeKitConfig
		Cams []cam
	}{*cfg.HomeKit, cams})
	return string(b)
}

// inHomeKit is a camera the bridge shows: a wired one, not set to homekit_off.
// A battery camera is left out, so the Home app never wakes it.
func inHomeKit(c config.Camera) bool {
	return !c.Sleeps() && !c.HomeKitOff
}

// reportsMotion is a camera whose motion reaches the alert relay: a wired
// camera, heard on its own alert connection or on its NVR's, or one with a
// motion_topic. A battery camera behind a hub is never held open for it.
func reportsMotion(c config.Camera) bool {
	return !c.Sleeps() || c.MotionTopic != ""
}

// liveStreams are the streams a camera's live view may send, in order: its
// sub stream when it runs one, which is what a phone screen needs and far
// lighter on Wi-Fi, then its main stream, for a camera with no sub stream
// or an H.265 one. homekit_main puts main first.
func liveStreams(c config.Camera) []string {
	order := []string{"sub", "main"}
	if c.HomeKitMain {
		order = []string{"main", "sub"}
	}
	var out []string
	for _, st := range order {
		if slices.Contains(c.Streams, st) {
			out = append(out, st)
		}
	}
	return out
}

// start builds and runs the bridge for m.cfg. Called with m.op held.
func (m *Manager) start() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bells == nil {
		m.bells = loadDoorbells(m.opts.Dir)
	}
	m.loadSpeakers()
	hk := m.cfg.HomeKit
	streams := map[string][]string{}
	var cams []Camera
	for _, c := range m.cfg.Cameras {
		if !inHomeKit(c) {
			continue
		}
		has, known := m.speakers[c.Name]
		cams = append(cams, Camera{Name: c.Name, Motion: reportsMotion(c), Doorbell: m.bells[c.Name], NoSpeaker: known && !has})
		streams[c.Name] = liveStreams(c)
	}
	opts := Options{
		Dir: m.opts.Dir, Name: hk.Name, Port: hk.Port, Pin: hk.Pin,
		Version: m.opts.Version, Cameras: cams, Snap: m.opts.Snap, Talk: m.opts.Talk, TalkSound: m.opts.TalkSound, TalkReturn: m.opts.TalkReturn,
	}
	if sub := m.opts.Subscribe; sub != nil {
		opts.Feed = func(camera string, choice int) (<-chan []byte, func(), bool) {
			sts := streams[camera]
			if choice >= len(sts) {
				return nil, nil, false
			}
			return sub(camera, sts[choice])
		}
	}
	b, err := New(opts)
	if err != nil {
		m.lastErr = err.Error()
		return err
	}
	saveSpeakers(m.opts.Dir, m.speakers)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	m.bridge, m.cancel, m.done, m.lastErr = b, cancel, done, ""
	go func() {
		defer close(done)
		if err := b.Run(ctx); err != nil {
			log.Printf("homekit: %v", err)
			m.mu.Lock()
			if m.bridge == b {
				m.lastErr = err.Error()
			}
			m.mu.Unlock()
		}
	}()
	return nil
}

// stop ends the running bridge and waits for it to let go of its port.
// Called with m.op held.
func (m *Manager) stop() {
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.bridge, m.cancel, m.done = nil, nil, nil
	m.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	<-done
}

// Stop stops the bridge, when reostream exits.
func (m *Manager) Stop() {
	m.op.Lock()
	defer m.op.Unlock()
	m.stop()
	m.mu.Lock()
	m.key = ""
	m.mu.Unlock()
}

// Alert passes a camera alert to the running bridge's motion sensors and
// doorbells. A camera's first doorbell press makes it a doorbell: the
// bridge is built again with the Doorbell service on it, and that press is
// not rung, since the Home app learns of the new service only when the
// bridge is added again.
func (m *Manager) Alert(camera, kind string, on bool) {
	m.mu.Lock()
	b := m.bridge
	learn := false
	if b != nil && kind == "visitor" && on && !m.bells[camera] && b.holds(camera) {
		if m.bells == nil {
			m.bells = map[string]bool{}
		}
		m.bells[camera] = true
		saveDoorbells(m.opts.Dir, m.bells)
		learn = true
	}
	m.mu.Unlock()
	if learn {
		log.Printf("homekit: %s: a doorbell press; it is a doorbell in HomeKit from now on. To see it as one, remove the bridge in the Home app and add it again", camera)
		go m.rebuild()
		return
	}
	if b != nil {
		b.Alert(camera, kind, on)
	}
}

// speakerSettle is how long Speaker waits for the other cameras' answers
// before building the bridge again, so a start where every camera answers
// in its first seconds rebuilds once rather than once a camera.
var speakerSettle = 5 * time.Second

// Speaker records whether camera has a speaker, as its stream connection
// read it from the camera. A camera on the running bridge whose answer
// differs from what the bridge was built with has the bridge built again,
// so a camera with no speaker loses the Home app's talk button (#67).
func (m *Manager) Speaker(camera string, has bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.loadSpeakers()
	if old, ok := m.speakers[camera]; ok && old == has {
		return
	}
	m.speakers[camera] = has
	b := m.bridge
	if b == nil {
		// The next start keeps it.
		return
	}
	saveSpeakers(m.opts.Dir, m.speakers)
	c, ok := b.camera(camera)
	if !ok || c.NoSpeaker == !has {
		return
	}
	if !has {
		log.Printf("homekit: %s: the camera has no speaker, so the Home app gets no talk button for it. If it still shows one, remove the bridge in the Home app and add it again", camera)
	}
	if m.respeak != nil {
		return
	}
	m.respeak = time.AfterFunc(speakerSettle, func() {
		m.mu.Lock()
		m.respeak = nil
		m.mu.Unlock()
		m.rebuild()
	})
}

// loadSpeakers reads speakers.json the first time it is needed. Called
// with m.mu held.
func (m *Manager) loadSpeakers() {
	if m.speakers != nil {
		return
	}
	m.speakers = map[string]bool{}
	b, err := os.ReadFile(filepath.Join(m.opts.Dir, "speakers.json"))
	if err != nil {
		return
	}
	if err := json.Unmarshal(b, &m.speakers); err != nil || m.speakers == nil {
		m.speakers = map[string]bool{}
	}
}

func saveSpeakers(dir string, speakers map[string]bool) {
	if len(speakers) == 0 {
		return
	}
	b, _ := json.Marshal(speakers)
	if err := os.WriteFile(filepath.Join(dir, "speakers.json"), b, 0o600); err != nil {
		log.Printf("homekit: %v", err)
	}
}

// rebuild builds the running bridge again with the same config.
func (m *Manager) rebuild() {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	// key, not cfg: Stop leaves cfg as it was, and a rebuild timed before
	// a Stop must not start the bridge again after it.
	on := m.key != ""
	m.mu.Unlock()
	if !on {
		return
	}
	m.stop()
	if err := m.start(); err != nil {
		log.Printf("homekit: %v", err)
	}
}

func loadDoorbells(dir string) map[string]bool {
	out := map[string]bool{}
	b, err := os.ReadFile(filepath.Join(dir, "doorbells.json"))
	if err != nil {
		return out
	}
	var names []string
	if json.Unmarshal(b, &names) == nil {
		for _, n := range names {
			out[n] = true
		}
	}
	return out
}

func saveDoorbells(dir string, bells map[string]bool) {
	var names []string
	for n := range bells {
		names = append(names, n)
	}
	slices.Sort(names)
	b, _ := json.Marshal(names)
	if err := os.WriteFile(filepath.Join(dir, "doorbells.json"), b, 0o600); err != nil {
		log.Printf("homekit: %v", err)
	}
}

// Status reports the bridge as it runs now.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := Status{Err: m.lastErr}
	b := m.bridge
	if b == nil {
		return st
	}
	st.On = true
	st.Name, st.Port = b.opts.Name, b.opts.Port
	st.Code, st.SetupURI, st.Paired = b.Pin(), b.SetupURI(), b.Paired()
	for _, c := range b.opts.Cameras {
		st.Cameras = append(st.Cameras, c.Name)
	}
	return st
}

// keptOnReset are the files a reset leaves: the code a person may have
// written down, the setup id beside it, and the accessory ids, so rooms
// set up again find the same cameras in the same places.
var keptOnReset = map[string]bool{"setup-code": true, "setup-id": true, "accessory-ids.json": true, "doorbells.json": true, "speakers.json": true}

// Reset forgets every pairing and the bridge's identity, so the Home app
// sees a new accessory and can add it again. The old one stays in the Home
// app, not responding, until it is removed there.
func (m *Manager) Reset() error {
	m.op.Lock()
	defer m.op.Unlock()
	m.mu.Lock()
	off := m.cfg == nil || m.cfg.HomeKit == nil
	m.mu.Unlock()
	if off {
		return errors.New("HomeKit is off")
	}
	m.stop()
	entries, err := os.ReadDir(m.opts.Dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		if e.IsDir() || keptOnReset[e.Name()] {
			continue
		}
		if err := os.Remove(filepath.Join(m.opts.Dir, e.Name())); err != nil {
			return fmt.Errorf("homekit: reset: %w", err)
		}
	}
	log.Printf("homekit: pairings and identity reset; remove the old bridge from the Home app and add it again")
	return m.start()
}

// setupURI is the X-HM:// payload a Home app scans: version 0, category
// bridge (2), reachable over IP (flag 2) and the setup code, in base 36,
// then the setup id that the bridge's mDNS "sh" record hashes.
func setupURI(code, setupID string) string {
	var n uint64
	for _, r := range code {
		n = n*10 + uint64(r-'0')
	}
	const categoryBridge, flagIP = 2, 2
	n |= flagIP<<27 | categoryBridge<<31
	const digits = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var b [9]byte
	for i := 8; i >= 0; i-- {
		b[i] = digits[n%36]
		n /= 36
	}
	return "X-HM://" + string(b[:]) + strings.ToUpper(setupID)
}
