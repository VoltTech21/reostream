package control

import (
	"context"
	"encoding/json"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/mqtt"
)

// The recorder's detections, whichever recorder it is, as one feed for the
// rules that follow them (light_follows, sound_follows, also_mark). Frigate
// says the most: every tracked object on <prefix>/events with its label and
// zones, and each camera's motion on <prefix>/<camera>/motion. Any other
// recorder is heard on [events] nvr_topic and says what it is told to:
// ON or OFF, a label, or labels with scores. Both arrive at the rules as
// Frigate-shaped objects, so a rule does not care which recorder it is.

// nvrListener is one rule set's share of the feed.
type nvrListener struct {
	event func(m frigateEventMsg, now time.Time)
	// motion is Frigate's whole-picture motion for camera; motionCams the
	// Frigate cameras it is wanted for.
	motion     func(camera string, on bool, now time.Time)
	motionCams []string
}

// nvrAlert is the label a recorder other than Frigate reports for an alert
// that names nothing, and that every one of its alerts also counts as: the
// rules' "any motion", read as any alert.
const nvrAlert = lightMotion

// nvrPulse ends an alert from a recorder that has never sent this camera an
// OFF: Blue Iris publishes on alert, and on reset only if told to.
const nvrPulse = time.Minute

// listenNVR subscribes once for every listener until ctx ends.
func (s *Server) listenNVR(ctx context.Context, ev config.EventsConfig, ls []nvrListener) {
	if len(ls) == 0 || ev.MQTT == "" {
		return
	}
	opts := mqtt.SubscribeOptions{
		Addr: ev.MQTT, ClientID: motionClientID(), User: ev.MQTTUser, Pass: ev.MQTTPassword,
		SkipRetained: true,
	}
	if ev.NVRKind() != "frigate" {
		g := newNVRGeneric(ev.NVRTopicFor(), ls)
		opts.OnError = func(err error) { log.Printf("control: nvr %s: %v", ev.NVRTopicFor(), err) }
		go g.expire(ctx)
		go mqtt.Subscribe(ctx, opts, []string{g.sub}, g.message)
		return
	}
	fp := strings.Trim(ev.FrigatePrefix, "/")
	if fp == "" {
		fp = "frigate"
	}
	topics := []string{fp + "/events"}
	for _, l := range ls {
		for _, c := range l.motionCams {
			if t := fp + "/" + c + "/motion"; !slices.Contains(topics, t) {
				topics = append(topics, t)
			}
		}
	}
	opts.OnError = func(err error) { log.Printf("control: nvr %s/events: %v", fp, err) }
	go mqtt.Subscribe(ctx, opts, topics, func(topic string, payload []byte) {
		now := time.Now()
		if cam, ok := strings.CutSuffix(strings.TrimPrefix(topic, fp+"/"), "/motion"); ok {
			for _, l := range ls {
				if l.motion != nil && slices.Contains(l.motionCams, cam) {
					l.motion(cam, string(payload) == "ON", now)
				}
			}
			return
		}
		var m frigateEventMsg
		if json.Unmarshal(payload, &m) != nil {
			return
		}
		for _, l := range ls {
			if l.event != nil {
				l.event(m, now)
			}
		}
	})
}

// nvrGeneric turns a recorder's ON, OFF and labels into objects.
type nvrGeneric struct {
	sub   string         // the subscription, {camera}'s level as +
	match *regexp.Regexp // the camera's name out of a topic
	ls    []nvrListener

	mu       sync.Mutex
	open     map[string]map[string]bool // camera -> labels in view
	at       map[string]time.Time       // camera -> its last ON
	sendsOff map[string]bool            // camera -> it has sent an OFF
}

func newNVRGeneric(pattern string, ls []nvrListener) *nvrGeneric {
	levels := strings.Split(pattern, "/")
	re := make([]string, len(levels))
	for i, l := range levels {
		if strings.Contains(l, "{camera}") {
			a, b, _ := strings.Cut(l, "{camera}")
			re[i] = regexp.QuoteMeta(a) + "(.+?)" + regexp.QuoteMeta(b)
			levels[i] = "+"
		} else {
			re[i] = regexp.QuoteMeta(l)
		}
	}
	return &nvrGeneric{
		sub: strings.Join(levels, "/"), match: regexp.MustCompile("^" + strings.Join(re, "/") + "$"), ls: ls,
		open: map[string]map[string]bool{}, at: map[string]time.Time{}, sendsOff: map[string]bool{},
	}
}

func (g *nvrGeneric) message(topic string, payload []byte) {
	m := g.match.FindStringSubmatch(topic)
	if m == nil {
		return
	}
	on, labels := parseNVRPayload(payload)
	g.alert(m[1], on, labels, time.Now())
}

func (g *nvrGeneric) alert(camera string, on bool, labels []string, now time.Time) {
	g.mu.Lock()
	var msgs []frigateEventMsg
	if on {
		g.at[camera] = now
		if g.open[camera] == nil {
			g.open[camera] = map[string]bool{}
		}
		for _, l := range append([]string{nvrAlert}, labels...) {
			typ := "update"
			if !g.open[camera][l] {
				typ = "new"
			}
			g.open[camera][l] = true
			msgs = append(msgs, nvrObject(camera, l, typ))
		}
	} else {
		g.sendsOff[camera] = true
		msgs = g.endLocked(camera)
	}
	g.mu.Unlock()
	g.deliver(msgs, now)
}

func (g *nvrGeneric) endLocked(camera string) []frigateEventMsg {
	var msgs []frigateEventMsg
	for l := range g.open[camera] {
		msgs = append(msgs, nvrObject(camera, l, "end"))
	}
	delete(g.open, camera)
	return msgs
}

func (g *nvrGeneric) deliver(msgs []frigateEventMsg, now time.Time) {
	for _, m := range msgs {
		for _, l := range g.ls {
			if l.event != nil {
				l.event(m, now)
			}
		}
	}
}

// expire ends the alerts of cameras that never say OFF, nvrPulse after
// their last ON.
func (g *nvrGeneric) expire(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			g.expireAt(now)
		}
	}
}

func (g *nvrGeneric) expireAt(now time.Time) {
	g.mu.Lock()
	var msgs []frigateEventMsg
	for cam := range g.open {
		if !g.sendsOff[cam] && now.Sub(g.at[cam]) >= nvrPulse {
			msgs = append(msgs, g.endLocked(cam)...)
		}
	}
	g.mu.Unlock()
	g.deliver(msgs, now)
}

func nvrObject(camera, label, typ string) frigateEventMsg {
	return frigateEventMsg{Type: typ, After: frigateObject{ID: "nvr:" + camera + ":" + label, Camera: camera, Label: label}}
}

var nvrScored = regexp.MustCompile(`([A-Za-z][A-Za-z _-]*?)\s*:\s*\d+(?:\.\d+)?%?`)

// parseNVRPayload reads what a recorder said: whether the alert is on, and
// the labels it named. JSON takes "on" or "state" and "label", "labels" or
// "memo"; text is ON or OFF (also 1/0, true/false), labels with scores as
// Blue Iris's &MEMO has them ("person:87%,car:61%"), or one label alone.
// Anything else that is not empty is an alert naming nothing: a recorder
// told to send its alert text is still saying something happened.
func parseNVRPayload(b []byte) (on bool, labels []string) {
	text := strings.TrimSpace(string(b))
	var j map[string]any
	if strings.HasPrefix(text, "{") && json.Unmarshal([]byte(text), &j) == nil {
		on = true
		for _, k := range []string{"on", "state", "active"} {
			if v, ok := j[k]; ok {
				on = truthy(v)
				break
			}
		}
		for _, k := range []string{"label", "labels", "memo", "object", "objects"} {
			switch v := j[k].(type) {
			case string:
				labels = append(labels, nvrLabels(v)...)
			case []any:
				for _, x := range v {
					if s, ok := x.(string); ok {
						labels = append(labels, nvrLabels(s)...)
					}
				}
			}
		}
		return on, dedupe(labels)
	}
	switch strings.ToLower(text) {
	case "", "off", "0", "false", "clear", "reset", "end", "stop":
		return false, nil
	case "on", "1", "true", "alert", "triggered", "motion", "start":
		return true, nil
	}
	return true, dedupe(nvrLabels(text))
}

func truthy(v any) bool {
	switch v := v.(type) {
	case bool:
		return v
	case float64:
		return v != 0
	case string:
		on, _ := parseNVRPayload([]byte(v))
		return on
	}
	return false
}

// nvrLabels picks the labels out of text: the scored ones when there are
// any, else the text itself when it is one word.
func nvrLabels(text string) []string {
	var out []string
	for _, m := range nvrScored.FindAllStringSubmatch(text, -1) {
		out = append(out, normLabel(m[1]))
	}
	if len(out) > 0 {
		return out
	}
	t := strings.TrimSpace(text)
	if t != "" && !strings.ContainsAny(t, " ,;:") {
		if l := normLabel(t); l != nvrAlert {
			out = append(out, l)
		}
	}
	return out
}

func normLabel(s string) string {
	return strings.ReplaceAll(strings.ToLower(strings.TrimSpace(s)), " ", "_")
}

func dedupe(in []string) []string {
	var out []string
	for _, s := range in {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}
