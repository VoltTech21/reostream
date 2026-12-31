package control

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/talk"
)

// sound_follows: a camera's saved clip played through its own speaker, over
// talk, when the recorder sees what the rule names, instead of the camera's siren
// on the camera's own detection. Talk rather than the siren because the
// siren takes at most 10 seconds and plays only the one sound the camera
// holds, and because talk is what every camera with a speaker here takes
// (docs/camera-capabilities.md).

// clipRate is the clip's sample rate on disk: what the page renders to, and
// what the cameras here take talk at, so nothing is resampled on the way.
const clipRate = 16000

// clipMax is the longest clip the page uploads.
const clipMax = 30 * time.Second

type soundRule struct {
	lightRule // Frigate, Labels, Zones, Hours, Dark; Hold unused
	Cooldown  time.Duration
	// ByCamera follows the camera's own alerts, which arrive as events
	// on Frigate camFeed(Camera) with the alert's kind as their id.
	ByCamera bool
	Clips    []string // config.SoundClip for the uploaded clip
	Order    string
	After    time.Duration
}

// soundMaxRun bounds one run of sound_after: a person who never leaves,
// or a recorder that never sends the end, does not play all night.
const soundMaxRun = 10 * time.Minute

// camFeed is the Frigate camera name a camera's own alerts are filed
// under; no recorder camera has the colon.
func camFeed(camera string) string { return "camera:" + camera }

func soundRules(cams []config.Camera) []soundRule {
	var out []soundRule
	for _, c := range cams {
		if !c.FrigateSound() && !c.CameraSound() {
			continue
		}
		follows, zones := c.SoundFollows, c.SoundZones
		if c.CameraSound() {
			follows, zones = camFeed(c.Name), nil
		}
		lr := lightRules([]config.Camera{{Name: c.Name, LightFollows: follows, LightLabels: c.SoundLabels,
			LightZones: zones, LightHours: c.SoundHours}})[0]
		r := soundRule{lightRule: lr, Cooldown: time.Duration(c.SoundCooldown) * time.Second,
			ByCamera: c.CameraSound(), Clips: c.SoundClips, Order: c.SoundOrder,
			After: time.Duration(c.SoundAfter) * time.Second}
		if r.Cooldown == 0 {
			r.Cooldown = time.Minute
		}
		if len(r.Clips) == 0 {
			r.Clips = []string{config.SoundClip}
		}
		if r.Order == "" {
			r.Order = "rotate"
		}
		out = append(out, r)
	}
	return out
}

func describeSoundRule(r soundRule) string {
	d := strings.Join(r.Labels, ", ")
	if len(r.Zones) > 0 {
		d += " in " + strings.Join(r.Zones, ", ")
	}
	if r.ByCamera {
		d += " on the camera's own detection"
	}
	if len(r.Clips) > 1 {
		d += fmt.Sprintf(", %d clips (%s)", len(r.Clips), map[string]string{"rotate": "the next each time", "random": "one at random", "all": "all of them"}[r.Order])
	}
	if r.After > 0 {
		d += fmt.Sprintf(", playing on until %s after it leaves", r.After)
	}
	d += fmt.Sprintf(", at most once every %s", r.Cooldown)
	if r.Hours {
		d += fmt.Sprintf(", %02d:%02d to %02d:%02d", r.From/60, r.From%60, r.To/60, r.To%60)
	}
	if r.Dark {
		d += ", while the camera says night"
	}
	return d
}

// soundFollower decides when one rule's clip plays: once for each object
// that comes to match, no sooner than the cooldown after the last play.
type soundFollower struct {
	rule  soundRule
	night func() bool

	mu      sync.Mutex
	seen    map[string]time.Time // objects already answered, by Frigate id
	last    time.Time            // the last play ended
	gone    time.Time            // the last answered object left
	playing bool
	turn    int
}

// keepGoing reports whether a run with sound_after plays another round:
// something answered is still there, or left less than After ago.
func (f *soundFollower) keepGoing(now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rule.After <= 0 {
		return false
	}
	for id, t := range f.seen {
		if now.Sub(t) > lightStale {
			delete(f.seen, id)
		}
	}
	return len(f.seen) > 0 || now.Before(f.gone.Add(f.rule.After))
}

// round is the clips one round plays, by the rule's order.
func (f *soundFollower) round() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.rule.Clips
	switch {
	case len(c) <= 1 || f.rule.Order == "all":
		return c
	case f.rule.Order == "random":
		return []string{c[rand.IntN(len(c))]}
	}
	f.turn++
	return []string{c[(f.turn-1)%len(c)]}
}

// done ends a run; the cooldown counts from here.
func (f *soundFollower) done(now time.Time) {
	f.mu.Lock()
	f.playing = false
	f.last = now
	f.mu.Unlock()
}

func newSoundFollower(r soundRule, night func() bool) *soundFollower {
	return &soundFollower{rule: r, night: night, seen: map[string]time.Time{}}
}

// event reports whether m should play the clip now, and what for.
func (f *soundFollower) event(m frigateEventMsg, now time.Time) (why string, play bool) {
	o := m.After
	if o.ID == "" || o.Camera != f.rule.Frigate {
		return "", false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, t := range f.seen {
		if now.Sub(t) > lightStale {
			delete(f.seen, id)
		}
	}
	if m.Type == "end" {
		if _, was := f.seen[o.ID]; was {
			f.gone = now
		}
		delete(f.seen, o.ID)
		return "", false
	}
	zone, ok := f.rule.matches(o)
	if !ok {
		return "", false
	}
	if _, was := f.seen[o.ID]; was {
		// One play per person: refreshed, so a long visit is not
		// forgotten and played again at lightStale.
		f.seen[o.ID] = now
		return "", false
	}
	f.seen[o.ID] = now
	if !f.rule.inHours(now) || (f.rule.Dark && (f.night == nil || !f.night())) {
		return "", false
	}
	if f.playing || (!f.last.IsZero() && now.Sub(f.last) < f.rule.Cooldown) {
		return "", false
	}
	f.playing = true
	f.last = now
	why = o.Label
	if zone != "" {
		why += " in " + zone
	}
	return why, true
}

// clipPath is where a camera's clip is kept: beside the config, so it is on
// the same volume and survives a container being replaced.
func (s *Server) clipPath(camera string) string {
	return filepath.Join(filepath.Dir(s.opts.ConfigPath), "sounds", camera+".pcm")
}

func readClip(path string) ([]int16, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pcm := make([]int16, len(raw)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(raw[2*i:]))
	}
	return pcm, nil
}

// errClipBusy is a play asked for while the camera's speaker is in use.
var errClipBusy = errors.New("the speaker is in use")

// clipPlayer keeps one clip at a time on each camera.
type clipPlayer struct {
	mu      sync.Mutex
	playing map[string]bool
}

func (p *clipPlayer) claim(camera string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.playing[camera] {
		return false
	}
	if p.playing == nil {
		p.playing = map[string]bool{}
	}
	p.playing[camera] = true
	return true
}

func (p *clipPlayer) release(camera string) {
	p.mu.Lock()
	delete(p.playing, camera)
	p.mu.Unlock()
}

// playClip plays camera's saved clip through its speaker and returns once
// it has finished. Someone talking through the camera, or another clip
// still playing, wins: the clip is not played over them.
func (s *Server) playClip(ctx context.Context, cam Camera) error {
	return s.playPCM(ctx, cam, s.clipPath(cam.Name), "no clip uploaded for "+cam.Name)
}

// playPCM plays the clip at path through cam's speaker; missing is the
// error when there is no file.
func (s *Server) playPCM(ctx context.Context, cam Camera, path, missing string) error {
	pcm, err := readClip(path)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New(missing)
	}
	if err != nil {
		return err
	}
	if len(pcm) == 0 {
		return fmt.Errorf("the clip for %s is empty", cam.Name)
	}
	return s.playSamples(ctx, cam, pcm)
}

// playSamples plays 16 kHz mono samples through cam's speaker over talk,
// returning once they have played.
func (s *Server) playSamples(ctx context.Context, cam Camera, pcm []int16) error {
	if talk.Speaking(cam.Name) || !s.clips.claim(cam.Name) {
		return errClipBusy
	}
	defer s.clips.release(cam.Name)
	sess, err := talk.Open(ctx, func(ctx context.Context) (*baichuan.Conn, error) {
		return baichuan.Dial(ctx, cam.Address, baichuan.Options{
			Username: cam.Username, Password: cam.Password, Channel: cam.Channel, UID: cam.UID,
		})
	})
	if err != nil {
		return err
	}
	defer sess.Close()
	sess.SetGain(cam.TalkGainDB)
	// Real time, in 20 ms pieces, as a back channel arrives: the camera
	// plays what it is given as it comes and keeps no long buffer.
	piece := clipRate / 50
	next := time.Now()
	for off := 0; off < len(pcm); off += piece {
		if err := sess.Write(clipRate, pcm[off:min(off+piece, len(pcm))]); err != nil {
			return err
		}
		next = next.Add(20 * time.Millisecond)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Until(next)):
		}
	}
	return nil
}

// soundPlayer plays each rule's clips on the detections it is fed, the
// recorder's through nvr and the cameras' own through camera.
type soundPlayer struct {
	s         *Server
	ctx       context.Context
	followers []*soundFollower
}

func (s *Server) followSounds(ctx context.Context, cams []config.Camera) *soundPlayer {
	p := &soundPlayer{s: s, ctx: ctx}
	for _, r := range soundRules(cams) {
		p.followers = append(p.followers, newSoundFollower(r, func() bool { return s.nights.night(r.Camera) }))
		from := r.Frigate + " on the recorder"
		if r.ByCamera {
			from = "its own detections"
		}
		log.Printf("control: %s: sound follows %s (%s)", r.Camera, from, describeSoundRule(r))
	}
	return p
}

// nvr is the recorder's listener, nil when no rule follows the recorder.
func (p *soundPlayer) nvr() *nvrListener {
	for _, f := range p.followers {
		if !f.rule.ByCamera {
			return &nvrListener{event: p.event}
		}
	}
	return nil
}

// camera is a camera's own alert. Plain motion plays nothing: it is every
// shadow, as with also_mark.
func (p *soundPlayer) camera(camera, kind string, on bool, now time.Time) {
	if kind == "motion" {
		return
	}
	p.event(camEvent(camera, kind, on), now)
}

// camEvent is a camera's own alert as a recorder event: one object per
// kind, alive while the alert is on.
func camEvent(camera, kind string, on bool) frigateEventMsg {
	typ := "new"
	if !on {
		typ = "end"
	}
	return frigateEventMsg{Type: typ, After: frigateObject{ID: kind, Camera: camFeed(camera), Label: frigateLabel(kind)}}
}

func (p *soundPlayer) event(m frigateEventMsg, now time.Time) {
	for _, f := range p.followers {
		why, play := f.event(m, now)
		if play {
			go p.run(f, why)
		}
	}
}

// run plays a round of clips, and with sound_after keeps playing rounds
// until keepGoing says stop. Someone talking ends it.
func (p *soundPlayer) run(f *soundFollower, why string) {
	defer func() { f.done(time.Now()) }()
	cam, err := p.s.byName(f.rule.Camera)
	if err != nil {
		return
	}
	stop := time.Now().Add(soundMaxRun)
	for {
		for _, clip := range f.round() {
			pctx, cancel := context.WithTimeout(p.ctx, clipMax+15*time.Second)
			err := p.s.playSound(pctx, cam, clip)
			cancel()
			if errors.Is(err, errClipBusy) {
				log.Printf("control: %s: sound_follows: stopped for %s: %v", cam.Name, why, err)
				return
			}
			if err != nil {
				log.Printf("control: %s: sound_follows: %s for %s not played: %v", cam.Name, clipLabel(clip), why, err)
				continue
			}
			log.Printf("control: %s: played %s for %s", cam.Name, clipLabel(clip), why)
		}
		if p.ctx.Err() != nil || time.Now().After(stop) || !f.keepGoing(time.Now()) {
			return
		}
		select {
		case <-p.ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

func clipLabel(clip string) string {
	if clip == config.SoundClip {
		return "the clip"
	}
	return "clip " + strconv.Quote(clip)
}

// playSound plays the uploaded clip, or the quick reply of that name.
func (s *Server) playSound(ctx context.Context, cam Camera, clip string) error {
	if clip == config.SoundClip {
		return s.playClip(ctx, cam)
	}
	path, err := s.replyPath(cam.Name, clip)
	if err != nil {
		return err
	}
	return s.playPCM(ctx, cam, path, "no clip named "+strconv.Quote(clip)+" for "+cam.Name)
}
