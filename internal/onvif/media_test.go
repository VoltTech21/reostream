package onvif

import (
	"net/http"
	"strings"
	"testing"
)

const (
	dev   = "/onvif/device_service"
	media = "/onvif/media_service"
	ptzP  = "/onvif/ptz_service"
)

func TestGetServicesListsThreeNamespaces(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := call(t, ts, dev, `<GetServices xmlns="http://www.onvif.org/ver10/device/wsdl"><IncludeCapability>false</IncludeCapability></GetServices>`)
	if code != 200 {
		t.Fatalf("status %d\n%s", code, body)
	}
	host := strings.TrimPrefix(ts.URL, "http://")
	mustContain(t, body,
		"<tds:Namespace>http://www.onvif.org/ver10/device/wsdl</tds:Namespace>",
		"<tds:Namespace>http://www.onvif.org/ver10/media/wsdl</tds:Namespace>",
		"<tds:Namespace>http://www.onvif.org/ver20/ptz/wsdl</tds:Namespace>",
		"<tds:XAddr>http://"+host+"/onvif/ptz_service</tds:XAddr>")
	if strings.Contains(body, "imaging") {
		t.Error("imaging is advertised")
	}
}

func TestGetCapabilitiesHasMediaAndPTZ(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, dev, `<GetCapabilities xmlns="http://www.onvif.org/ver10/device/wsdl"><Category>All</Category></GetCapabilities>`)
	host := strings.TrimPrefix(ts.URL, "http://")
	mustContain(t, body, "<tt:Media><tt:XAddr>http://"+host+"/onvif/media_service</tt:XAddr>", "<tt:PTZ><tt:XAddr>http://"+host+"/onvif/ptz_service</tt:XAddr>")
}

func TestGetSystemDateAndTimeNeedsNoLogin(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := post(t, ts, dev, envelopeWith("", `<GetSystemDateAndTime xmlns="http://www.onvif.org/ver10/device/wsdl"/>`))
	if code != 200 {
		t.Fatalf("status %d\n%s", code, body)
	}
	mustContain(t, body, "<tt:UTCDateTime>", "<tt:Year>")
}

func TestGetProfilesNeedsALogin(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := post(t, ts, media, envelopeWith("", getProfiles))
	if code != http.StatusBadRequest && code != http.StatusUnauthorized {
		t.Fatalf("status %d", code)
	}
	mustContain(t, body, "ter:NotAuthorized")
}

func TestGetProfilesCarriesPTZDefaults(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := call(t, ts, media, getProfiles)
	if code != 200 {
		t.Fatalf("status %d\n%s", code, body)
	}
	i := strings.Index(body, `token="porch"`)
	if i < 0 {
		t.Fatalf("no porch profile\n%s", body)
	}
	back, porch := body[:i], body[i:]
	mustContain(t, back,
		`<trt:Profiles token="back_yard" fixed="true">`,
		"<tt:VideoEncoderConfiguration",
		"<tt:DefaultContinuousPanTiltVelocitySpace>http://www.onvif.org/ver10/tptz/PanTiltSpaces/VelocityGenericSpace</tt:DefaultContinuousPanTiltVelocitySpace>",
		"<tt:DefaultContinuousZoomVelocitySpace>http://www.onvif.org/ver10/tptz/ZoomSpaces/VelocityGenericSpace</tt:DefaultContinuousZoomVelocitySpace>",
		"<tt:DefaultRelativePanTiltTranslationSpace>http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationSpaceFov</tt:DefaultRelativePanTiltTranslationSpace>",
		"<tt:DefaultRelativeZoomTranslationSpace>http://www.onvif.org/ver10/tptz/ZoomSpaces/TranslationGenericSpace</tt:DefaultRelativeZoomTranslationSpace>",
		"<tt:DefaultAbsoluteZoomPositionSpace>http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace</tt:DefaultAbsoluteZoomPositionSpace>")
	mustContain(t, porch, "<tt:DefaultContinuousPanTiltVelocitySpace>")
	for _, no := range []string{"DefaultRelativePanTiltTranslationSpace", "DefaultContinuousZoomVelocitySpace", "DefaultAbsoluteZoomPositionSpace"} {
		if strings.Contains(porch, no) {
			t.Errorf("porch has %s", no)
		}
	}
}

func TestGetVideoSources(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, media, `<GetVideoSources xmlns="http://www.onvif.org/ver10/media/wsdl"/>`)
	mustContain(t, body, `<trt:VideoSources token="back_yard">`, `<tt:Width>3840</tt:Width>`)
}

func TestGetStreamUri(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, media, `<GetStreamUri xmlns="http://www.onvif.org/ver10/media/wsdl"><StreamSetup><Stream xmlns="http://www.onvif.org/ver10/schema">RTP-Unicast</Stream></StreamSetup><ProfileToken>porch</ProfileToken></GetStreamUri>`)
	mustContain(t, body, "<tt:Uri>rtsp://192.0.2.1:8561/porch</tt:Uri>")
}

func TestUnknownOperationIsActionNotSupported(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := call(t, ts, media, `<GetOSDs xmlns="http://www.onvif.org/ver10/media/wsdl"/>`)
	if code == 200 {
		t.Fatal("answered 200")
	}
	mustContain(t, body, "ter:ActionNotSupported")
}

func TestUnknownProfileIsNoProfileFault(t *testing.T) {
	_, ts := newTestServer(t)
	code, body := call(t, ts, media, `<GetProfile xmlns="http://www.onvif.org/ver10/media/wsdl"><ProfileToken>nope</ProfileToken></GetProfile>`)
	if code != http.StatusBadRequest {
		t.Fatalf("status %d\n%s", code, body)
	}
	mustContain(t, body, "ter:NoProfile")
}

func TestGetProfileByToken(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, media, `<GetProfile xmlns="http://www.onvif.org/ver10/media/wsdl"><ProfileToken>porch</ProfileToken></GetProfile>`)
	mustContain(t, body, `<trt:Profile token="porch" fixed="true">`)
	if strings.Contains(body, "back_yard") {
		t.Error("GetProfile porch carries back_yard")
	}
}

func TestGetDeviceInformation(t *testing.T) {
	_, ts := newTestServer(t)
	_, body := call(t, ts, dev, `<GetDeviceInformation xmlns="http://www.onvif.org/ver10/device/wsdl"/>`)
	mustContain(t, body, "<tds:Manufacturer>reostream</tds:Manufacturer>")
}

// reostream's RTSP listens on 0.0.0.0, which is no address to connect to:
// the URI gets the host Frigate reached ONVIF on.
func TestGetStreamUriFillsAnUnspecifiedHost(t *testing.T) {
	f := &wildBackend{}
	ts := httptestServer(t, New(f, "frigate", "s3cret", false).Handler())
	_, body := call(t, ts, media, `<GetStreamUri xmlns="http://www.onvif.org/ver10/media/wsdl"><ProfileToken>porch</ProfileToken></GetStreamUri>`)
	host := strings.Split(strings.TrimPrefix(ts.URL, "http://"), ":")[0]
	mustContain(t, body, "<tt:Uri>rtsp://"+host+":8561/porch</tt:Uri>")
}
