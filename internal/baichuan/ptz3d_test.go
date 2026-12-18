package baichuan

import (
	"strings"
	"testing"
)

func TestPtz3DLocationBody(t *testing.T) {
	b := ptz3DBody(0, 0.375, 0.375, 0.25, 0.25, 32)
	for _, want := range []string{
		`<Ptz3DLocation version="1.1">`, `<channelId>0</channelId>`,
		`<topLeftX>0.3750</topLeftX>`, `<topLeftY>0.3750</topLeftY>`,
		`<width>0.2500</width>`, `<height>0.2500</height>`,
		`<speed>32</speed>`, `<streamType>mainStream</streamType>`,
	} {
		if !strings.Contains(b, want) {
			t.Errorf("body lacks %s:\n%s", want, b)
		}
	}
}

// A size-1 box may start left of or above the view (the spike's
// (0.25, 0, 1, 1) panned); only the size is held to 0.01..1.
func TestPtz3DLocationClamps(t *testing.T) {
	b := ptz3DBody(2, -1.5, 0.2, 3, 0, 99)
	for _, want := range []string{`<channelId>2</channelId>`, `<topLeftX>-1.0000</topLeftX>`, `<width>1.0000</width>`, `<height>0.0100</height>`, `<speed>64</speed>`} {
		if !strings.Contains(b, want) {
			t.Errorf("body lacks %s:\n%s", want, b)
		}
	}
}

func TestPtzZoomToBody(t *testing.T) {
	b := zoomToBody(1, 20)
	for _, want := range []string{`<StartZoomFocus version="1.1">`, `<channelId>1</channelId>`, `<command>zoomPos</command>`, `<movePos>20</movePos>`} {
		if !strings.Contains(b, want) {
			t.Errorf("body lacks %s:\n%s", want, b)
		}
	}
}

func TestPtzPositionParses(t *testing.T) {
	p, tl, err := parsePtzPosition([]byte(`<?xml version="1.0" encoding="UTF-8" ?><body><ptzCurPos version="1.1"><pPos>800</pPos><tPos>200</tPos></ptzCurPos></body>`))
	if err != nil || p != 800 || tl != 200 {
		t.Fatalf("got %d, %d, %v", p, tl, err)
	}
}

func TestPtzPositionUnknown(t *testing.T) {
	p, tl, err := parsePtzPosition([]byte(`<body><ptzCurPos version="1.1"><pPos>-1</pPos><tPos>-1</tPos></ptzCurPos></body>`))
	if err != nil || p != -1 || tl != -1 {
		t.Fatalf("got %d, %d, %v", p, tl, err)
	}
}
