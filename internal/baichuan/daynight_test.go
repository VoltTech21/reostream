package baichuan

import (
	"strings"
	"testing"
)

func TestParseDayNightStat(t *testing.T) {
	// The Duo 3's reply at dusk, 12-08.
	doc := []byte(`<?xml version="1.0" encoding="UTF-8" ?><body><DayNightThreshold version="1.1"><channelId>0</channelId><threshold>custom</threshold><stat>night</stat><thresholdval><min>0</min><max>100</max><cur>50</cur></thresholdval></DayNightThreshold></body>`)
	if night, ok := ParseDayNightStat(doc); !ok || !night {
		t.Fatalf("night reply read as night=%v ok=%v", night, ok)
	}
	day := []byte(strings.Replace(string(doc), "night", "day", 1))
	if night, ok := ParseDayNightStat(day); !ok || night {
		t.Fatalf("day reply read as night=%v ok=%v", night, ok)
	}
	if _, ok := ParseDayNightStat([]byte(`<body><DayNightThreshold><threshold>auto</threshold></DayNightThreshold></body>`)); ok {
		t.Fatal("a reply without stat was read as a mode")
	}
}
