package onvif

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// moveTimeout bounds one camera command started by a request.
const moveTimeout = 15 * time.Second

func (s *Server) ptz(q *request) bool {
	switch q.op {
	case "GetServiceCapabilities":
		reply(q, `<tptz:GetServiceCapabilitiesResponse><tptz:Capabilities EFlip="false" Reverse="false" `+
			`GetCompatibleConfigurations="false" MoveStatus="true" StatusPosition="true"/></tptz:GetServiceCapabilitiesResponse>`)
	case "GetNodes":
		var b strings.Builder
		b.WriteString(`<tptz:GetNodesResponse>`)
		for _, p := range s.b.Profiles() {
			b.WriteString(nodeXML("tptz:PTZNode", p))
		}
		b.WriteString(`</tptz:GetNodesResponse>`)
		reply(q, b.String())
	case "GetNode":
		var in struct {
			NodeToken string `xml:"NodeToken"`
		}
		q.decode(&in)
		p, err := s.profile(in.NodeToken)
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:GetNodeResponse>`+nodeXML("tptz:PTZNode", p)+`</tptz:GetNodeResponse>`)
	case "GetConfigurations":
		var b strings.Builder
		b.WriteString(`<tptz:GetConfigurationsResponse>`)
		for _, p := range s.b.Profiles() {
			b.WriteString(ptzConfigurationXML("tptz:PTZConfiguration", p))
		}
		b.WriteString(`</tptz:GetConfigurationsResponse>`)
		reply(q, b.String())
	case "GetConfiguration":
		var in struct {
			Token string `xml:"PTZConfigurationToken"`
		}
		q.decode(&in)
		p, err := s.profile(in.Token)
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:GetConfigurationResponse>`+ptzConfigurationXML("tptz:PTZConfiguration", p)+`</tptz:GetConfigurationResponse>`)
	case "GetConfigurationOptions":
		var in struct {
			Token string `xml:"ConfigurationToken"`
		}
		q.decode(&in)
		p, err := s.profile(in.Token)
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:GetConfigurationOptionsResponse><tptz:PTZConfigurationOptions>`+
			`<tt:Spaces>`+spacesXML(p)+`</tt:Spaces>`+
			`<tt:PTZTimeout><tt:Min>PT1S</tt:Min><tt:Max>PT60S</tt:Max></tt:PTZTimeout>`+
			`</tptz:PTZConfigurationOptions></tptz:GetConfigurationOptionsResponse>`)
	case "GetStatus":
		var in profileToken
		q.decode(&in)
		st, err := s.b.Status(in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:GetStatusResponse><tptz:PTZStatus><tt:Position>`+
			fmt.Sprintf(`<tt:PanTilt x="%s" y="%s" space="http://www.onvif.org/ver10/tptz/PanTiltSpaces/PositionGenericSpace"/>`, num(st.Pan), num(st.Tilt))+
			fmt.Sprintf(`<tt:Zoom x="%s" space="%s"/>`, num(st.Zoom), spaceAbsZoom)+
			`</tt:Position><tt:MoveStatus><tt:PanTilt>`+moving(st.PanTiltMoving)+`</tt:PanTilt><tt:Zoom>`+moving(st.ZoomMoving)+
			`</tt:Zoom></tt:MoveStatus><tt:UtcTime>`+time.Now().UTC().Format("2006-01-02T15:04:05Z")+
			`</tt:UtcTime></tptz:PTZStatus></tptz:GetStatusResponse>`)
	case "ContinuousMove", "Stop", "RelativeMove", "AbsoluteMove", "GotoPreset":
		var tok profileToken
		q.decode(&tok)
		s.cancelTimeout(tok.ProfileToken)
		return s.move(q)
	case "GetPresets", "SetPreset", "RemovePreset":
		return s.move(q)
	default:
		return false
	}
	return true
}

// move answers the commands that move a camera, and the presets.
func (s *Server) move(q *request) bool {
	switch q.op {
	case "ContinuousMove":
		var in struct {
			ProfileToken string `xml:"ProfileToken"`
			Velocity     struct {
				PanTilt *vec `xml:"PanTilt"`
				Zoom    *vec `xml:"Zoom"`
			} `xml:"Velocity"`
			Timeout string `xml:"Timeout"`
		}
		q.decode(&in)
		pan, tilt := in.Velocity.PanTilt.xy()
		zoom, _ := in.Velocity.Zoom.xy()
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		if err := s.b.Continuous(ctx, in.ProfileToken, pan, tilt, zoom); err != nil {
			fail(q, err)
			return true
		}
		if d, ok := isoDuration(in.Timeout); ok && d > 0 {
			s.stopAfter(in.ProfileToken, d)
		}
		reply(q, `<tptz:ContinuousMoveResponse/>`)
	case "Stop":
		var in profileToken
		q.decode(&in)
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		if err := s.b.Stop(ctx, in.ProfileToken); err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:StopResponse/>`)
	case "RelativeMove":
		var in struct {
			ProfileToken string `xml:"ProfileToken"`
			Translation  struct {
				PanTilt *vec `xml:"PanTilt"`
				Zoom    *vec `xml:"Zoom"`
			} `xml:"Translation"`
		}
		q.decode(&in)
		p, err := s.profile(in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		if !p.FOV {
			writeFault(q.w, http.StatusBadRequest, "env:Sender", faultInvalidArgVal, "This camera has no relative move")
			return true
		}
		x, y := in.Translation.PanTilt.xy()
		zoom, _ := in.Translation.Zoom.xy()
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		if err := s.b.Relative(ctx, p.Token, clamp1(x), clamp1(y), clamp1(zoom)); err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:RelativeMoveResponse/>`)
	case "AbsoluteMove":
		var in struct {
			ProfileToken string `xml:"ProfileToken"`
			Position     struct {
				PanTilt *vec `xml:"PanTilt"`
				Zoom    *vec `xml:"Zoom"`
			} `xml:"Position"`
		}
		q.decode(&in)
		p, err := s.profile(in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		if in.Position.PanTilt != nil || in.Position.Zoom == nil || !p.AbsoluteZoom {
			writeFault(q.w, http.StatusBadRequest, "env:Sender", faultInvalidArgVal, "Only an absolute zoom is supported")
			return true
		}
		z, _ := in.Position.Zoom.xy()
		if z < 0 {
			z = 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		if err := s.b.AbsoluteZoom(ctx, p.Token, clamp1(z)); err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:AbsoluteMoveResponse/>`)
	case "GetPresets":
		var in profileToken
		q.decode(&in)
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		ps, err := s.b.Presets(ctx, in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		var b strings.Builder
		b.WriteString(`<tptz:GetPresetsResponse>`)
		for _, pr := range ps {
			fmt.Fprintf(&b, `<tptz:Preset token="%s"><tt:Name>%s</tt:Name></tptz:Preset>`, esc(pr.Token), esc(pr.Name))
		}
		b.WriteString(`</tptz:GetPresetsResponse>`)
		reply(q, b.String())
	case "GotoPreset", "RemovePreset":
		var in struct {
			ProfileToken string `xml:"ProfileToken"`
			PresetToken  string `xml:"PresetToken"`
		}
		q.decode(&in)
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		do := s.b.GotoPreset
		if q.op == "RemovePreset" {
			do = s.b.RemovePreset
		}
		if err := do(ctx, in.ProfileToken, strings.TrimSpace(in.PresetToken)); err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:`+q.op+`Response/>`)
	case "SetPreset":
		var in struct {
			ProfileToken string `xml:"ProfileToken"`
			PresetName   string `xml:"PresetName"`
			PresetToken  string `xml:"PresetToken"`
		}
		q.decode(&in)
		ctx, cancel := context.WithTimeout(context.Background(), moveTimeout)
		defer cancel()
		tok, err := s.b.SetPreset(ctx, in.ProfileToken, strings.TrimSpace(in.PresetToken), strings.TrimSpace(in.PresetName))
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<tptz:SetPresetResponse><tptz:PresetToken>`+esc(tok)+`</tptz:PresetToken></tptz:SetPresetResponse>`)
	default:
		return false
	}
	return true
}

// vec is a Vector2D or Vector1D. Frigate's AbsoluteMove may send the zoom
// as a bare number rather than an x attribute, so the text is read too.
type vec struct {
	X    *float64 `xml:"x,attr"`
	Y    *float64 `xml:"y,attr"`
	Text string   `xml:",chardata"`
}

func (v *vec) xy() (x, y float64) {
	if v == nil {
		return 0, 0
	}
	if v.X != nil {
		x = *v.X
	} else if f, err := strconv.ParseFloat(strings.TrimSpace(v.Text), 64); err == nil {
		x = f
	}
	if v.Y != nil {
		y = *v.Y
	}
	return x, y
}

func clamp1(v float64) float64 {
	if v < -1 {
		return -1
	}
	if v > 1 {
		return 1
	}
	return v
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func moving(m bool) string {
	if m {
		return "MOVING"
	}
	return "IDLE"
}

var isoRE = regexp.MustCompile(`^PT(?:(\d+(?:\.\d+)?)H)?(?:(\d+(?:\.\d+)?)M)?(?:(\d+(?:\.\d+)?)S)?$`)

// isoDuration reads the PTnHnMnS form ONVIF timeouts use.
func isoDuration(s string) (time.Duration, bool) {
	m := isoRE.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil || s == "PT" {
		return 0, false
	}
	var d time.Duration
	for i, unit := range []time.Duration{time.Hour, time.Minute, time.Second} {
		if m[i+1] != "" {
			f, _ := strconv.ParseFloat(m[i+1], 64)
			d += time.Duration(f * float64(unit))
		}
	}
	return d, true
}

func space2D(tag, uri, lo, hi string) string {
	r := `<tt:Min>` + lo + `</tt:Min><tt:Max>` + hi + `</tt:Max>`
	return `<tt:` + tag + `><tt:URI>` + uri + `</tt:URI><tt:XRange>` + r + `</tt:XRange><tt:YRange>` + r + `</tt:YRange></tt:` + tag + `>`
}

func space1D(tag, uri, lo, hi string) string {
	return `<tt:` + tag + `><tt:URI>` + uri + `</tt:URI><tt:XRange><tt:Min>` + lo + `</tt:Min><tt:Max>` + hi + `</tt:Max></tt:XRange></tt:` + tag + `>`
}

// spacesXML is p's spaces with their ranges, in the schema's order.
func spacesXML(p Profile) string {
	var b strings.Builder
	if p.AbsoluteZoom {
		b.WriteString(space1D("AbsoluteZoomPositionSpace", spaceAbsZoom, "0", "1"))
	}
	if p.FOV {
		b.WriteString(space2D("RelativePanTiltTranslationSpace", spaceFOV, "-1", "1"))
		if p.Zoom {
			b.WriteString(space1D("RelativeZoomTranslationSpace", spaceRelZoom, "-1", "1"))
		}
	}
	if p.PanTilt {
		b.WriteString(space2D("ContinuousPanTiltVelocitySpace", spaceVelocityPT, "-1", "1"))
	}
	if p.Zoom {
		b.WriteString(space1D("ContinuousZoomVelocitySpace", spaceVelocityZoom, "-1", "1"))
	}
	if p.PanTilt {
		b.WriteString(space1D("PanTiltSpeedSpace", spaceSpeedPT, "0", "1"))
	}
	if p.Zoom {
		b.WriteString(space1D("ZoomSpeedSpace", spaceSpeedZoom, "0", "1"))
	}
	return b.String()
}

func nodeXML(tag string, p Profile) string {
	t := esc(p.Token)
	return `<` + tag + ` token="` + t + `" FixedHomePosition="false"><tt:Name>` + t + `</tt:Name>` +
		`<tt:SupportedPTZSpaces>` + spacesXML(p) + `</tt:SupportedPTZSpaces>` +
		`<tt:MaximumNumberOfPresets>64</tt:MaximumNumberOfPresets><tt:HomeSupported>false</tt:HomeSupported></` + tag + `>`
}
