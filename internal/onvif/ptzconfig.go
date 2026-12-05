package onvif

import (
	"fmt"
	"strings"
)

// The spaces reostream offers (docs/design/onvif-ptz.md).
const (
	spaceVelocityPT   = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/VelocityGenericSpace"
	spaceVelocityZoom = "http://www.onvif.org/ver10/tptz/ZoomSpaces/VelocityGenericSpace"
	spaceFOV          = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/TranslationSpaceFov"
	spaceRelZoom      = "http://www.onvif.org/ver10/tptz/ZoomSpaces/TranslationGenericSpace"
	spaceAbsZoom      = "http://www.onvif.org/ver10/tptz/ZoomSpaces/PositionGenericSpace"
	spaceSpeedPT      = "http://www.onvif.org/ver10/tptz/PanTiltSpaces/GenericSpeedSpace"
	spaceSpeedZoom    = "http://www.onvif.org/ver10/tptz/ZoomSpaces/ZoomGenericSpeedSpace"
)

// ptzConfigurationXML is p's PTZ configuration. Its Default*Space elements
// are what Frigate reads to decide which controls a camera gets; they are
// in the schema's order, which zeep parses by.
func ptzConfigurationXML(tag string, p Profile) string {
	if !p.PanTilt && !p.Zoom {
		return ""
	}
	t := esc(p.Token)
	var b strings.Builder
	fmt.Fprintf(&b, `<%s token="%s"><tt:Name>%s</tt:Name><tt:UseCount>1</tt:UseCount><tt:NodeToken>%s</tt:NodeToken>`, tag, t, t, t)
	if p.AbsoluteZoom {
		b.WriteString(`<tt:DefaultAbsoluteZoomPositionSpace>` + spaceAbsZoom + `</tt:DefaultAbsoluteZoomPositionSpace>`)
	}
	if p.FOV {
		b.WriteString(`<tt:DefaultRelativePanTiltTranslationSpace>` + spaceFOV + `</tt:DefaultRelativePanTiltTranslationSpace>`)
		if p.Zoom {
			b.WriteString(`<tt:DefaultRelativeZoomTranslationSpace>` + spaceRelZoom + `</tt:DefaultRelativeZoomTranslationSpace>`)
		}
	}
	if p.PanTilt {
		b.WriteString(`<tt:DefaultContinuousPanTiltVelocitySpace>` + spaceVelocityPT + `</tt:DefaultContinuousPanTiltVelocitySpace>`)
	}
	if p.Zoom {
		b.WriteString(`<tt:DefaultContinuousZoomVelocitySpace>` + spaceVelocityZoom + `</tt:DefaultContinuousZoomVelocitySpace>`)
	}
	b.WriteString(`<tt:DefaultPTZSpeed>`)
	if p.PanTilt {
		b.WriteString(`<tt:PanTilt x="1" y="1" space="` + spaceSpeedPT + `"/>`)
	}
	if p.Zoom {
		b.WriteString(`<tt:Zoom x="1" space="` + spaceSpeedZoom + `"/>`)
	}
	b.WriteString(`</tt:DefaultPTZSpeed><tt:DefaultPTZTimeout>PT10S</tt:DefaultPTZTimeout></` + tag + `>`)
	return b.String()
}
