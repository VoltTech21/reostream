package onvif

import (
	"strings"
	"testing"
	"time"
)

const ptzNS = `xmlns="http://www.onvif.org/ver20/ptz/wsdl"`
const ttNS = `xmlns="http://www.onvif.org/ver10/schema"`

func TestServiceCapabilitiesHaveMoveStatus(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, ptzP, `<GetServiceCapabilities `+ptzNS+`/>`)
	mustContain(t, body, `<tptz:Capabilities`, `MoveStatus="true"`)
}

func TestConfigurationOptionsAdvertiseFOV(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, ptzP, `<GetConfigurationOptions `+ptzNS+`><ConfigurationToken>back_yard</ConfigurationToken></GetConfigurationOptions>`)
	mustContain(t, body,
		`<tt:RelativePanTiltTranslationSpace><tt:URI>http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationSpaceFov</tt:URI><tt:XRange><tt:Min>-1</tt:Min><tt:Max>1</tt:Max></tt:XRange><tt:YRange><tt:Min>-1</tt:Min><tt:Max>1</tt:Max></tt:YRange>`,
		`<tt:AbsoluteZoomPositionSpace><tt:URI>http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace</tt:URI><tt:XRange><tt:Min>0</tt:Min><tt:Max>1</tt:Max></tt:XRange>`,
		`<tt:RelativeZoomTranslationSpace><tt:URI>http://www.onvif.org/ver10/tptz/ZoomSpaces/TranslationGenericSpace</tt:URI>`)
	_, porch := call(t, ts, ptzP, `<GetConfigurationOptions `+ptzNS+`><ConfigurationToken>porch</ConfigurationToken></GetConfigurationOptions>`)
	if strings.Contains(porch, "TranslationSpaceFov") {
		t.Error("porch offers the FOV space")
	}
	mustContain(t, porch, `<tt:ContinuousPanTiltVelocitySpace>`)
}

func TestNodesAndConfigurations(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, ptzP, `<GetNodes `+ptzNS+`/>`)
	mustContain(t, body, `<tptz:PTZNode token="back_yard"`, `<tt:SupportedPTZSpaces>`, `<tt:ContinuousPanTiltVelocitySpace>`)
	_, body = call(t, ts, ptzP, `<GetConfigurations `+ptzNS+`/>`)
	mustContain(t, body, `<tptz:PTZConfiguration token="porch">`)
	_, body = call(t, ts, ptzP, `<GetConfiguration `+ptzNS+`><PTZConfigurationToken>back_yard</PTZConfigurationToken></GetConfiguration>`)
	mustContain(t, body, `<tptz:PTZConfiguration token="back_yard">`)
}

func TestContinuousMovePassesVelocity(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<ContinuousMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Velocity><PanTilt `+ttNS+` x="0.5" y="0"/></Velocity></ContinuousMove>`)
	call(t, ts, ptzP, `<ContinuousMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Velocity><Zoom `+ttNS+` x="-0.5"/></Velocity></ContinuousMove>`)
	got := strings.Join(f.called(), "|")
	if got != "Continuous back_yard 0.5 0 0|Continuous back_yard 0 0 -0.5" {
		t.Fatalf("calls %s", got)
	}
}

func TestContinuousMoveTimeoutStops(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<ContinuousMove `+ptzNS+`><ProfileToken>porch</ProfileToken><Velocity><PanTilt `+ttNS+` x="0.5" y="0"/></Velocity><Timeout>PT0.2S</Timeout></ContinuousMove>`)
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		c := f.called()
		if len(c) == 2 && c[1] == "Stop porch" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("no Stop within 400 ms: %v", f.called())
}

func TestStop(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<Stop `+ptzNS+`><ProfileToken>porch</ProfileToken><PanTilt>true</PanTilt><Zoom>true</Zoom></Stop>`)
	if c := f.called(); len(c) != 1 || c[0] != "Stop porch" {
		t.Fatalf("calls %v", c)
	}
}

func TestRelativeMoveFOV(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<RelativeMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Translation><PanTilt `+ttNS+` x="0.4" y="-0.2" space="http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationSpaceFov"/><Zoom `+ttNS+` x="0.3"/></Translation><Speed><PanTilt `+ttNS+` x="1" y="1"/></Speed></RelativeMove>`)
	call(t, ts, ptzP, `<RelativeMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Translation><PanTilt `+ttNS+` x="-1" y="1" space="http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationSpaceFov"/></Translation></RelativeMove>`)
	got := strings.Join(f.called(), "|")
	if got != "Relative back_yard 0.4 -0.2 0.3|Relative back_yard -1 1 0" {
		t.Fatalf("calls %s", got)
	}
}

func TestRelativeMoveRefusedWithoutFOV(t *testing.T) {
	f, ts := newTestServer(t)
	code, body := call(t, ts, ptzP, `<RelativeMove `+ptzNS+`><ProfileToken>porch</ProfileToken><Translation><PanTilt `+ttNS+` x="0.4" y="0"/></Translation></RelativeMove>`)
	if code == 200 || len(f.called()) != 0 {
		t.Fatalf("porch moved relative: %d %v", code, f.called())
	}
	mustContain(t, body, "ter:InvalidArgVal")
}

func TestAbsoluteMoveZoomOnly(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<AbsoluteMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Position><Zoom `+ttNS+` x="0.6"/></Position><Speed><Zoom `+ttNS+` x="1"/></Speed></AbsoluteMove>`)
	call(t, ts, ptzP, `<AbsoluteMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Position><Zoom `+ttNS+`>0.25</Zoom></Position></AbsoluteMove>`)
	got := strings.Join(f.called(), "|")
	if got != "AbsoluteZoom back_yard 0.6|AbsoluteZoom back_yard 0.25" {
		t.Fatalf("calls %s", got)
	}
	code, body := call(t, ts, ptzP, `<AbsoluteMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Position><PanTilt `+ttNS+` x="0.1" y="0.1"/></Position></AbsoluteMove>`)
	if code == 200 {
		t.Fatal("absolute pan/tilt answered 200")
	}
	mustContain(t, body, "ter:InvalidArgVal")
}

func TestGetStatusShape(t *testing.T) {
	f, ts := newTestServer(t)
	f.status = Status{Pan: 0.1, Tilt: -0.2, Zoom: 0.5, PanTiltMoving: true}
	_, body := call(t, ts, ptzP, `<GetStatus `+ptzNS+`><ProfileToken>back_yard</ProfileToken></GetStatus>`)
	mustContain(t, body, `<tptz:PTZStatus>`, `<tt:PanTilt x="0.1" y="-0.2"`, `<tt:Zoom x="0.5"`,
		`<tt:MoveStatus><tt:PanTilt>MOVING</tt:PanTilt><tt:Zoom>IDLE</tt:Zoom></tt:MoveStatus>`, `<tt:UtcTime>`)
}

func TestPresetsRoundTrip(t *testing.T) {
	f, ts := newTestServer(t)
	f.presets = []Preset{{Token: "0", Name: "Gate"}, {Token: "3", Name: "Drive & yard"}}
	_, body := call(t, ts, ptzP, `<GetPresets `+ptzNS+`><ProfileToken>back_yard</ProfileToken></GetPresets>`)
	mustContain(t, body, `<tptz:Preset token="0"><tt:Name>Gate</tt:Name>`, `<tt:Name>Drive &amp; yard</tt:Name>`)
	call(t, ts, ptzP, `<GotoPreset `+ptzNS+`><ProfileToken>back_yard</ProfileToken><PresetToken>3</PresetToken></GotoPreset>`)
	_, body = call(t, ts, ptzP, `<SetPreset `+ptzNS+`><ProfileToken>back_yard</ProfileToken><PresetName>Home</PresetName></SetPreset>`)
	mustContain(t, body, `<tptz:PresetToken>7</tptz:PresetToken>`)
	call(t, ts, ptzP, `<RemovePreset `+ptzNS+`><ProfileToken>back_yard</ProfileToken><PresetToken>3</PresetToken></RemovePreset>`)
	got := strings.Join(f.called(), "|")
	if got != `GotoPreset back_yard 3|SetPreset back_yard "" Home|RemovePreset back_yard 3` {
		t.Fatalf("calls %s", got)
	}
}

func TestPTZUnknownProfileFault(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := call(t, ts, ptzP, `<GetStatus `+ptzNS+`><ProfileToken>nope</ProfileToken></GetStatus>`)
	if code != 400 {
		t.Fatalf("status %d", code)
	}
	mustContain(t, body, "ter:NoProfile")
}

// A ContinuousMove's Timeout stops that move, not one sent after it.
func TestTimeoutDoesNotStopALaterMove(t *testing.T) {
	f, ts := newTestServer(t)
	call(t, ts, ptzP, `<ContinuousMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Velocity><PanTilt `+ttNS+` x="0.5" y="0"/></Velocity><Timeout>PT0.2S</Timeout></ContinuousMove>`)
	call(t, ts, ptzP, `<RelativeMove `+ptzNS+`><ProfileToken>back_yard</ProfileToken><Translation><PanTilt `+ttNS+` x="0.4" y="0"/></Translation></RelativeMove>`)
	time.Sleep(400 * time.Millisecond)
	for _, c := range f.called() {
		if c == "Stop back_yard" {
			t.Fatalf("the first move's Timeout stopped the second: %v", f.called())
		}
	}
}
