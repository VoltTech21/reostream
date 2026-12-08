package control

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/mqtt"
	"github.com/VoltTech21/reostream/internal/talk"
)

// sound_follows: a camera's saved clip played through its own speaker, over
// talk, when Frigate sees what the rule names, instead of the camera's siren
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
}

func soundRules(cams []config.Camera) []soundRule {
	var out []soundRule
	for _, c := range cams {
		if !c.FrigateSound() {
			continue
		}
		lr := lightRules([]config.Camera{{Name: c.Name, LightFollows: c.SoundFollows, LightLabels: c.SoundLabels,
			LightZones: c.SoundZones, LightHours: c.SoundHours}})[0]
		r := soundRule{lightRule: lr, Cooldown: time.Duration(c.SoundCooldown) * time.Second}
		if r.Cooldown == 0 {
			r.Cooldown = time.Minute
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

	mu   sync.Mutex
	seen map[string]time.Time // objects already answered, by Frigate id
	last time.Time            // the last play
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
	if !f.last.IsZero() && now.Sub(f.last) < f.rule.Cooldown {
		return "", false
	}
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

// followSounds listens to Frigate's events and plays each rule's clip
// until ctx ends.
func (s *Server) followSounds(ctx context.Context, ev config.EventsConfig, cams []config.Camera) {
	rules := soundRules(cams)
	if len(rules) == 0 {
		return
	}
	fp := strings.Trim(ev.FrigatePrefix, "/")
	if fp == "" {
		fp = "frigate"
	}
	followers := make([]*soundFollower, len(rules))
	for i, r := range rules {
		followers[i] = newSoundFollower(r, func() bool { return s.nights.night(r.Camera) })
		log.Printf("control: %s: sound follows Frigate %s (%s)", r.Camera, r.Frigate, describeSoundRule(r))
	}
	go mqtt.Subscribe(ctx, mqtt.SubscribeOptions{
		Addr: ev.MQTT, ClientID: motionClientID(), User: ev.MQTTUser, Pass: ev.MQTTPassword,
		SkipRetained: true,
		OnError:      func(err error) { log.Printf("control: sound_follows: %s/events: %v", fp, err) },
	}, []string{fp + "/events"}, func(_ string, payload []byte) {
		var m frigateEventMsg
		if json.Unmarshal(payload, &m) != nil {
			return
		}
		now := time.Now()
		for _, f := range followers {
			why, play := f.event(m, now)
			if !play {
				continue
			}
			cam, err := s.byName(f.rule.Camera)
			if err != nil {
				continue
			}
			go func() {
				pctx, cancel := context.WithTimeout(ctx, clipMax+15*time.Second)
				defer cancel()
				if err := s.playClip(pctx, cam); err != nil {
					log.Printf("control: %s: sound_follows: clip for %s not played: %v", cam.Name, why, err)
					return
				}
				log.Printf("control: %s: played the clip for %s", cam.Name, why)
			}()
		}
	})
}
