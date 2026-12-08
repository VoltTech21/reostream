package alarms

import (
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// Shaped like a real push from an RLC-810A (front_door, 2026-10-24): motion
// with no AI type, then a person.
func TestStateAndChanges(t *testing.T) {
	md, _ := baichuan.ParseAlarmEvents([]byte(`<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1"><AlarmEvent version="1.1"><channelId>0</channelId><status>MD</status><AItype>none</AItype><recording>0</recording><timeStamp>0</timeStamp></AlarmEvent></AlarmEventList></body>`))
	person, _ := baichuan.ParseAlarmEvents([]byte(`<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1"><AlarmEvent version="1.1"><channelId>0</channelId><status>MD</status><AItype>people</AItype><recording>1</recording><timeStamp>0</timeStamp></AlarmEvent></AlarmEventList></body>`))
	quiet, _ := baichuan.ParseAlarmEvents([]byte(`<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1"><AlarmEvent version="1.1"><channelId>0</channelId><status>none</status><AItype>none</AItype><recording>0</recording><timeStamp>0</timeStamp></AlarmEvent></AlarmEventList></body>`))
	now := time.Now()
	a, b, c := stateOf(md), stateOf(person), stateOf(quiet)
	if !a.Motion || len(a.Objects) != 0 || !b.Motion || len(b.Objects) != 1 || b.Objects[0] != "person" || c.Motion {
		t.Fatalf("states %+v %+v %+v", a, b, c)
	}
	ch := diff("front_door", now, State{}, a)
	if len(ch) != 1 || ch[0].Kind != "motion" || !ch[0].On {
		t.Fatalf("motion start: %+v", ch)
	}
	ch = diff("front_door", now, a, b)
	if len(ch) != 1 || ch[0].Kind != "person" || !ch[0].On {
		t.Fatalf("person start: %+v", ch)
	}
	ch = diff("front_door", now, b, c)
	if len(ch) != 2 {
		t.Fatalf("both should end: %+v", ch)
	}
}

func TestDoorbellPressIsVisitorNotMotion(t *testing.T) {
	doc := []byte(`<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1"><AlarmEvent version="1.1"><channelId>0</channelId><status>visitor</status><AItype>none</AItype><recording>0</recording><timeStamp>0</timeStamp></AlarmEvent></AlarmEventList></body>`)
	ev, err := baichuan.ParseAlarmEvents(doc)
	if err != nil {
		t.Fatal(err)
	}
	s := stateOf(ev)
	if s.Motion || len(s.Objects) != 1 || s.Objects[0] != "visitor" {
		t.Fatalf("got %+v", s)
	}
	ev[0].Status = "MD,visitor"
	if s := stateOf(ev); !s.Motion || len(s.Objects) != 1 {
		t.Fatalf("MD,visitor: got %+v", s)
	}
}

// Captured from an E1 fisheye with its lens covered (2026-12-08).
const dayNightPush = `<?xml version="1.0" encoding="UTF-8" ?> <body> <DayNightEventList version="1.1"> <DayNightEvent version="1.1"> <channelId>0</channelId> <switching>1</switching> <mode>night</mode> </DayNightEvent> </DayNightEventList> </body>`

func TestDayNightPushIsNotAnAlarm(t *testing.T) {
	list, ok := baichuan.ParseDayNight([]byte(dayNightPush))
	if !ok || len(list) != 1 || !list[0].Night || !list[0].Switching || list[0].Channel != 0 {
		t.Fatalf("got %+v %v", list, ok)
	}
	// Read as an alarm it has no events: the watcher must not take that
	// as "nothing seen" and end motion in progress.
	if ev, err := baichuan.ParseAlarmEvents([]byte(dayNightPush)); err != nil || len(ev) != 0 {
		t.Fatalf("as an alarm: %+v %v", ev, err)
	}
	day, ok := baichuan.ParseDayNight([]byte(strings.Replace(strings.Replace(dayNightPush, "night</mode>", "day</mode>", 1), "<switching>1", "<switching>0", 1)))
	if !ok || day[0].Night || day[0].Switching {
		t.Fatalf("day: %+v", day)
	}
	if _, ok := baichuan.ParseDayNight([]byte(`<?xml version="1.0" encoding="UTF-8" ?><body><AlarmEventList version="1.1"><AlarmEvent version="1.1"><channelId>0</channelId><status>MD</status></AlarmEvent></AlarmEventList></body>`)); ok {
		t.Fatal("an alarm read as day and night")
	}
}
