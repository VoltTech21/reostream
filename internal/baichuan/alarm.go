package baichuan

import (
	"context"
	"encoding/xml"
	"fmt"
	"strings"
)

// Camera alarms: after message 31 (header only, documented in the
// protocol notes as "start motion alarm") the camera pushes message 33,
// AlarmEventList, each time its own detection state changes.

const (
	msgAlarmStart = 31
	msgAlarmEvent = 33
)

// AlarmEvent is one state the camera reported.
type AlarmEvent struct {
	Channel int
	// Status is the camera's own word for what it sees ("MD" for motion,
	// "none" when it stops), and AI the object types it named, if any.
	Status    string
	AI        []string
	Recording bool
	Raw       []byte
}

// statusWords splits Status, which the firmware builds as a comma list
// ("MD", "visitor", "MD,visitor", "IOAlarm", "none").
func (e AlarmEvent) statusWords() []string {
	var out []string
	for _, w := range strings.Split(strings.ToLower(e.Status), ",") {
		if w = strings.TrimSpace(w); w != "" && w != "none" {
			out = append(out, w)
		}
	}
	return out
}

// Motion reports whether the camera says something is moving. A doorbell's
// call button arrives as status "visitor"; that is a press, not motion.
func (e AlarmEvent) Motion() bool {
	for _, w := range e.statusWords() {
		if w != "visitor" {
			return true
		}
	}
	return false
}

// Visitor reports a doorbell's call button being pressed.
func (e AlarmEvent) Visitor() bool {
	for _, w := range e.statusWords() {
		if w == "visitor" {
			return true
		}
	}
	return false
}

// StartAlarms asks the camera to push its alarm events.
func (c *Conn) StartAlarms(ctx context.Context) error {
	h := Header{
		MsgID:     msgAlarmStart,
		Class:     ClassModern24,
		EncOffset: EncOffsetFor(byte(c.opts.Channel), 0, c.nextCounter(), 0),
	}
	if err := c.w.Write(h, nil); err != nil {
		return err
	}
	m, err := awaitMessage(ctx, c, msgAlarmStart)
	if err != nil {
		return err
	}
	if s := m.Header.Status(); s != 200 && s != 0 {
		return fmt.Errorf("baichuan: alarm start: camera answered status %d", s)
	}
	return nil
}

// ParseAlarmEvents reads one AlarmEventList.
func ParseAlarmEvents(doc []byte) ([]AlarmEvent, error) {
	var d struct {
		Events []struct {
			Channel   int    `xml:"channelId"`
			Status    string `xml:"status"`
			Recording int    `xml:"recording"`
			AIType    string `xml:"AItype"`
			AI        string `xml:"aiType"`
		} `xml:"AlarmEventList>AlarmEvent"`
	}
	if err := xml.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("baichuan: alarm events: %w", err)
	}
	var out []AlarmEvent
	for _, e := range d.Events {
		ev := AlarmEvent{Channel: e.Channel, Status: strings.TrimSpace(e.Status), Recording: e.Recording == 1, Raw: doc}
		for _, src := range []string{e.AIType, e.AI} {
			for _, t := range strings.Split(src, ",") {
				if t = strings.TrimSpace(t); t != "" && t != "none" {
					ev.AI = append(ev.AI, t)
				}
			}
		}
		out = append(out, ev)
	}
	return out, nil
}

// DayNight is the camera's own day and night switch, as its light sensor
// decides it: the IR cut filter, the IR lights and black and white.
//
// It arrives on message 33 too, as a DayNightEventList in place of the
// AlarmEventList. Captured on an E1 fisheye and its lens covered by hand
// (2026-12-08): switching 1 with the mode it is going to as the filter
// starts to move, then switching 0 about 8 s later once it has. A fresh
// session to a camera already at night hears the current mode within a
// second of message 31; one in daylight hears nothing.
type DayNight struct {
	Channel   int
	Night     bool
	Switching bool
}

// ParseDayNight reads a DayNightEventList; ok is false for any other
// message 33.
func ParseDayNight(doc []byte) (list []DayNight, ok bool) {
	var d struct {
		List *struct {
			Events []struct {
				Channel   int    `xml:"channelId"`
				Switching int    `xml:"switching"`
				Mode      string `xml:"mode"`
			} `xml:"DayNightEvent"`
		} `xml:"DayNightEventList"`
	}
	if xml.Unmarshal(doc, &d) != nil || d.List == nil {
		return nil, false
	}
	for _, e := range d.List.Events {
		list = append(list, DayNight{Channel: e.Channel, Night: strings.EqualFold(strings.TrimSpace(e.Mode), "night"), Switching: e.Switching == 1})
	}
	return list, true
}

// ParseDayNightStat reads the mode a camera is in now from its day and
// night threshold reply (296): <stat>night</stat> or <stat>day</stat>
// beside the threshold setting. Only some cameras push a DayNightEventList
// when they switch (the fisheye, whose Support item has <report>1</report>);
// the Duo 3 and RLC-810A never do, but all three answer 296 with the mode,
// and it follows the switch to within the 2 s it was polled at, lights on
// and off in a room and covered by hand (12-08).
func ParseDayNightStat(doc []byte) (night, ok bool) {
	var d struct {
		Stat string `xml:"DayNightThreshold>stat"`
	}
	if xml.Unmarshal(doc, &d) != nil {
		return false, false
	}
	switch strings.ToLower(strings.TrimSpace(d.Stat)) {
	case "night":
		return true, true
	case "day":
		return false, true
	}
	return false, false
}

// IsAlarmEvent reports whether a message is an alarm push.
func IsAlarmEvent(m Message) bool { return m.Header.MsgID == msgAlarmEvent }
