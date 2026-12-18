package control

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// light_follows: a camera's floodlight lit by the recorder's detections
// rather than the camera's own. They arrive as Frigate's objects (see
// nvrfeed.go): the light is on while any object matching the rule is in
// view, and for the hold after the last one leaves or ends.

// lightStale is how long an object may go without a message before it no
// longer holds the light on. Frigate sends an "end" for every object it
// tracked, but a restart of either side loses it, and without this a lost
// end would keep the light on all night.
const lightStale = 10 * time.Minute

// lightRetry spaces out attempts at a camera that refused or did not
// answer, so a camera that is down is not dialed every tick.
const lightRetry = 5 * time.Second

// lightMotion in a rule's labels is any motion Frigate sees on the camera,
// from <prefix>/<camera>/motion, not an object it has named. Zones do not
// narrow it: that topic is the whole picture.
const lightMotion = "motion"

func (r lightRule) anyMotion() bool { return slices.Contains(r.Labels, lightMotion) }

type lightRule struct {
	Camera   string   // reostream's camera, whose light this is
	Frigate  string   // Frigate's camera, whose detections light it
	Labels   []string // person when empty
	Zones    []string // anywhere when empty
	Hold     time.Duration
	Hours    bool // From and To apply
	From, To int  // minutes after midnight; may wrap
	// Dark lights it only while the camera's own light sensor has it at
	// night (light_hours = "dark"), as the camera's own trigger does.
	Dark bool
}

func lightRules(cams []config.Camera) []lightRule {
	var out []lightRule
	for _, c := range cams {
		if !c.FrigateLights() {
			continue
		}
		r := lightRule{Camera: c.Name, Frigate: c.LightFollows, Labels: c.LightLabels, Zones: c.LightZones,
			Hold: time.Duration(c.LightHold) * time.Second}
		if len(r.Labels) == 0 {
			r.Labels = []string{"person"}
		}
		if r.Hold == 0 {
			r.Hold = time.Minute
		}
		if config.LightHoursDark(c.LightHours) {
			r.Dark = true
		} else if c.LightHours != "" {
			if from, to, err := config.ParseHours(c.LightHours); err == nil {
				r.Hours, r.From, r.To = true, from, to
			}
		}
		out = append(out, r)
	}
	return out
}

func (r lightRule) inHours(t time.Time) bool {
	if !r.Hours {
		return true
	}
	m := t.Hour()*60 + t.Minute()
	if r.From < r.To {
		return m >= r.From && m < r.To
	}
	return m >= r.From || m < r.To
}

// frigateObject is the part of a Frigate event's "after" a rule reads.
type frigateObject struct {
	ID            string   `json:"id"`
	Camera        string   `json:"camera"`
	Label         string   `json:"label"`
	FalsePositive bool     `json:"false_positive"`
	Stationary    bool     `json:"stationary"`
	CurrentZones  []string `json:"current_zones"`
	// SubLabel is a string or [name, score]; also_mark reads it.
	SubLabel json.RawMessage `json:"sub_label"`
}

type frigateEventMsg struct {
	Type  string        `json:"type"`
	After frigateObject `json:"after"`
}

// matches reports whether o, as Frigate now sees it, should hold the light
// on, and in which zone. A stationary object does not: a car parked in the
// lot is still tracked, and would keep the light on until it drove off. A
// person who stops moving keeps it for the hold, and lights it again on
// the next step.
func (r lightRule) matches(o frigateObject) (zone string, ok bool) {
	if o.Camera != r.Frigate || o.FalsePositive || o.Stationary || !slices.Contains(r.Labels, o.Label) {
		return "", false
	}
	if len(r.Zones) == 0 {
		return "", true
	}
	for _, z := range o.CurrentZones {
		if slices.Contains(r.Zones, z) {
			return z, true
		}
	}
	return "", false
}

// lightFollower is one rule's state. It decides; run does the switching.
type lightFollower struct {
	rule lightRule
	// night reports the camera's own day and night mode, for a Dark rule.
	night func() bool

	mu       sync.Mutex
	inView   map[string]time.Time // Frigate object id -> its last matching message
	motionOn bool                 // Frigate's motion topic is ON, for an anyMotion rule
	motionAt time.Time            // when it last said ON
	lastSeen time.Time            // when a matching object was last in view
	why      string               // what last matched, for the log
}

func newLightFollower(r lightRule, night func() bool) *lightFollower {
	return &lightFollower{rule: r, night: night, inView: map[string]time.Time{}}
}

// mayLight reports whether the light may go on now. Once lit it stays on
// for as long as want says, whatever the camera then says: a camera whose
// own floodlight brightens the picture may call that day, and going out
// on it would only see the camera switch back to night and light again.
func (f *lightFollower) mayLight(lit bool) bool {
	return !f.rule.Dark || lit || (f.night != nil && f.night())
}

func (f *lightFollower) event(m frigateEventMsg, now time.Time) {
	o := m.After
	if o.ID == "" || o.Camera != f.rule.Frigate {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	zone, ok := f.rule.matches(o)
	if ok && m.Type != "end" {
		f.inView[o.ID] = now
		f.lastSeen = now
		f.why = o.Label
		if zone != "" {
			f.why += " in " + zone
		}
		return
	}
	if _, was := f.inView[o.ID]; was {
		delete(f.inView, o.ID)
		f.lastSeen = now
	}
}

// motion is Frigate's ON or OFF for the whole picture.
func (f *lightFollower) motion(on bool, now time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case on:
		f.motionOn, f.motionAt, f.why = true, now, "motion"
	case f.motionOn:
		f.motionOn = false
		f.lastSeen = now
	}
}

// want reports whether the light should be on at now.
func (f *lightFollower) want(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, t := range f.inView {
		if now.Sub(t) > lightStale {
			delete(f.inView, id)
		}
	}
	if !f.rule.inHours(now) {
		return false
	}
	// A lost OFF must not keep the light on all night, as with objects.
	if f.motionOn && now.Sub(f.motionAt) > lightStale {
		f.motionOn = false
		f.lastSeen = f.motionAt
	}
	if len(f.inView) > 0 || f.motionOn {
		return true
	}
	return !f.lastSeen.IsZero() && now.Sub(f.lastSeen) < f.rule.Hold
}

func (f *lightFollower) reason() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.why
}

// lightSwitch lights or puts out a camera's light, and fails unless the
// camera confirms it.
type lightSwitch func(ctx context.Context, camera string, on bool) error

// followLights drives each rule's light from the recorder's detections
// until ctx ends; the listener it returns is fed them.
func (s *Server) followLights(ctx context.Context, mq *mqtt.Client, prefix string, cams []config.Camera) *nvrListener {
	rules := lightRules(cams)
	if len(rules) == 0 {
		return nil
	}
	followers := make([]*lightFollower, len(rules))
	l := &nvrListener{}
	for i, r := range rules {
		followers[i] = newLightFollower(r, s.darkNow(r.Camera))
		if r.anyMotion() && !slices.Contains(l.motionCams, r.Frigate) {
			l.motionCams = append(l.motionCams, r.Frigate)
		}
	}
	l.motion = func(cam string, on bool, now time.Time) {
		for _, f := range followers {
			if f.rule.Frigate == cam && f.rule.anyMotion() {
				f.motion(on, now)
			}
		}
	}
	l.event = func(m frigateEventMsg, now time.Time) {
		for _, f := range followers {
			f.event(m, now)
		}
	}
	set := func(ctx context.Context, camera string, on bool) error {
		cam, err := s.byName(camera)
		if err != nil {
			return err
		}
		defer s.lights.forget(camera)
		st, reported, err := s.setFloodlightBC(ctx, cam, on)
		if err != nil {
			return err
		}
		if !reported {
			return fmt.Errorf("the camera sent no floodlight report")
		}
		if mq != nil {
			mq.Publish(prefix+"/"+camera+"/light", []byte(haOnOff(st.On())), 0, true)
		}
		if st.On() != on {
			return fmt.Errorf("the camera reports its light %s", onOff(st.On()))
		}
		return nil
	}
	for _, f := range followers {
		log.Printf("control: %s: light follows %s on the recorder (%s)", f.rule.Camera, f.rule.Frigate, describeRule(f.rule))
		go runLightFollower(ctx, f, set, time.Second)
	}
	return l
}

func describeRule(r lightRule) string {
	names := slices.Clone(r.Labels)
	if i := slices.Index(names, lightMotion); i >= 0 {
		names[i] = "any motion"
	}
	d := strings.Join(names, ", ")
	if len(r.Zones) > 0 {
		d += " in " + strings.Join(r.Zones, ", ")
	}
	d += fmt.Sprintf(", hold %s", r.Hold)
	if r.Hours {
		d += fmt.Sprintf(", %02d:%02d to %02d:%02d", r.From/60, r.From%60, r.To/60, r.To%60)
	}
	if r.Dark {
		d += ", while the camera says night"
	}
	return d
}

// runLightFollower switches f's light to match want, once per tick. It
// only puts out a light it lit: one switched on by hand, from the page or
// Home Assistant, is left alone.
func runLightFollower(ctx context.Context, f *lightFollower, set lightSwitch, tick time.Duration) {
	t := time.NewTicker(tick)
	defer t.Stop()
	lit := false
	var lastTry time.Time
	for {
		select {
		case <-ctx.Done():
			if lit {
				// Left on, it would stay on until someone noticed: the
				// rule that would have put it out is going away.
				off, cancel := context.WithTimeout(context.Background(), probeTimeout)
				set(off, f.rule.Camera, false)
				cancel()
			}
			return
		case now := <-t.C:
			w := f.want(now) && f.mayLight(lit)
			if w == lit || now.Sub(lastTry) < lightRetry {
				continue
			}
			lastTry = now
			c, cancel := context.WithTimeout(ctx, probeTimeout)
			err := set(c, f.rule.Camera, w)
			cancel()
			if err != nil {
				log.Printf("control: %s: light_follows: light %s: %v", f.rule.Camera, onOff(w), err)
				continue
			}
			lit = w
			if w {
				log.Printf("control: %s: light on for %s", f.rule.Camera, f.reason())
			} else {
				log.Printf("control: %s: light off", f.rule.Camera)
			}
		}
	}
}

// nightBook is each camera's own day and night mode, from its alarm
// session. A camera not heard from is at day, so a dark rule stays out
// until its camera has said night.
type nightBook struct {
	mu sync.Mutex
	m  map[string]bool
}

// set records camera's mode and reports whether it is the first heard and
// whether it changed.
func (b *nightBook) set(camera string, night bool) (first, changed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	was, known := b.m[camera]
	if b.m == nil {
		b.m = map[string]bool{}
	}
	b.m[camera] = night
	return !known, known && was != night
}

// nightPushed is the alert connection's day and night mode.
func (s *Server) nightPushed(camera string, night bool) {
	mode := "day"
	if night {
		mode = "night"
	}
	switch first, changed := s.nights.set(camera, night); {
	case first:
		s.reports.add(camera, mode)
	case changed:
		log.Printf("control: %s: the camera says %s", camera, mode)
	}
}

// darkAskEvery bounds the asks darkNow makes while someone stands in view
// in daylight, when the rule wants the light every tick.
var darkAskEvery = 5 * time.Second

// darkNow is a dark rule's question, asked of the camera (296) when Frigate
// has someone in view rather than waited for: the Duo 3 and RLC-810A never
// push their switch, and a read is 30-50 ms with the login. A camera that
// does not answer falls back to what its alarm session last said.
func (s *Server) darkNow(camera string) func() bool {
	var at time.Time
	var last bool
	return func() bool {
		if !at.IsZero() && time.Since(at) < darkAskEvery {
			return last
		}
		at = time.Now()
		last = s.nights.night(camera)
		cam, err := s.byName(camera)
		if err != nil {
			return last
		}
		ctx, cancel := context.WithTimeout(context.Background(), readTimeout)
		defer cancel()
		conn, err := s.dial(ctx, cam)
		if err != nil {
			return last
		}
		defer conn.Close()
		doc, status, err := baichuan.ReadConfig(ctx, conn, baichuan.MsgIDThresholdGet)
		if night, ok := baichuan.ParseDayNightStat(doc); err == nil && status == 200 && ok {
			s.nightPushed(camera, night)
			last = night
		}
		return last
	}
}

func (b *nightBook) night(camera string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.m[camera]
}

// reportBatch gathers what each camera first says on connecting, its
// floodlight and its day or night, into one log line per camera, instead of
// a line per fact per camera every time the alerts reconnect. A change
// afterwards is an event and is logged at once.
type reportBatch struct {
	mu      sync.Mutex
	pending map[string][]string
	// keep, when set, drops a fact at flush time, off the alert loop.
	keep func(camera, fact string) bool
}

// reportWindow is how long a camera's first facts are gathered: the
// floodlight report comes at login and day or night within dayNightQuiet.
var reportWindow = 5 * time.Second

func (b *reportBatch) add(camera, fact string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pending == nil {
		b.pending = map[string][]string{}
	}
	first := len(b.pending[camera]) == 0
	b.pending[camera] = append(b.pending[camera], fact)
	if first {
		time.AfterFunc(reportWindow, func() { b.flush(camera) })
	}
}

func (b *reportBatch) flush(camera string) {
	b.mu.Lock()
	facts := b.pending[camera]
	delete(b.pending, camera)
	keep := b.keep
	b.mu.Unlock()
	if keep != nil {
		facts = slices.DeleteFunc(facts, func(f string) bool { return !keep(camera, f) })
	}
	if len(facts) > 0 {
		log.Printf("control: %s reports: %s", camera, strings.Join(facts, ", "))
	}
}
