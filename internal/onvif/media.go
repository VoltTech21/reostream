package onvif

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

func (s *Server) media(q *request) bool {
	switch q.op {
	case "GetProfiles":
		var b strings.Builder
		b.WriteString(`<trt:GetProfilesResponse>`)
		for _, p := range s.b.Profiles() {
			b.WriteString(profileXML("trt:Profiles", p))
		}
		b.WriteString(`</trt:GetProfilesResponse>`)
		reply(q, b.String())
	case "GetProfile":
		var in profileToken
		q.decode(&in)
		p, err := s.profile(in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		reply(q, `<trt:GetProfileResponse>`+profileXML("trt:Profile", p)+`</trt:GetProfileResponse>`)
	case "GetVideoSources":
		var b strings.Builder
		b.WriteString(`<trt:GetVideoSourcesResponse>`)
		for _, p := range s.b.Profiles() {
			fmt.Fprintf(&b, `<trt:VideoSources token="%s"><tt:Framerate>15</tt:Framerate>`+
				`<tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution></trt:VideoSources>`,
				esc(p.Token), p.Width, p.Height)
		}
		b.WriteString(`</trt:GetVideoSourcesResponse>`)
		reply(q, b.String())
	case "GetStreamUri":
		var in profileToken
		q.decode(&in)
		uri, err := s.b.StreamURI(in.ProfileToken)
		if err != nil {
			fail(q, err)
			return true
		}
		uri = fillHost(uri, q.r.Host)
		reply(q, `<trt:GetStreamUriResponse><trt:MediaUri><tt:Uri>`+esc(uri)+`</tt:Uri>`+
			`<tt:InvalidAfterConnect>false</tt:InvalidAfterConnect><tt:InvalidAfterReboot>false</tt:InvalidAfterReboot>`+
			`<tt:Timeout>PT0S</tt:Timeout></trt:MediaUri></trt:GetStreamUriResponse>`)
	default:
		return false
	}
	return true
}

// profileXML is one media profile, as the element named tag.
func profileXML(tag string, p Profile) string {
	t := esc(p.Token)
	enc := p.Encoding
	if enc == "" {
		enc = "H264"
	}
	return fmt.Sprintf(`<%s token="%s" fixed="true"><tt:Name>%s</tt:Name>`+
		`<tt:VideoSourceConfiguration token="%s"><tt:Name>%s</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:SourceToken>%s</tt:SourceToken><tt:Bounds x="0" y="0" width="%d" height="%d"/></tt:VideoSourceConfiguration>`+
		`<tt:VideoEncoderConfiguration token="%s"><tt:Name>%s</tt:Name><tt:UseCount>1</tt:UseCount>`+
		`<tt:Encoding>%s</tt:Encoding><tt:Resolution><tt:Width>%d</tt:Width><tt:Height>%d</tt:Height></tt:Resolution>`+
		`<tt:Quality>5</tt:Quality>`+
		`<tt:Multicast><tt:Address><tt:Type>IPv4</tt:Type><tt:IPv4Address>0.0.0.0</tt:IPv4Address></tt:Address>`+
		`<tt:Port>0</tt:Port><tt:TTL>0</tt:TTL><tt:AutoStart>false</tt:AutoStart></tt:Multicast>`+
		`<tt:SessionTimeout>PT60S</tt:SessionTimeout></tt:VideoEncoderConfiguration>`+
		`%s</%s>`,
		tag, t, esc(p.Name), t, t, t, p.Width, p.Height, t, t, esc(enc), p.Width, p.Height,
		ptzConfigurationXML("tt:PTZConfiguration", p), tag)
}

// fillHost puts the host the client reached us on into a URI whose host
// is unspecified (0.0.0.0, ::, empty), keeping its port.
func fillHost(uri, reqHost string) string {
	u, err := url.Parse(uri)
	if err != nil {
		return uri
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); h != "" && (ip == nil || !ip.IsUnspecified()) {
		return uri
	}
	host := reqHost
	if hh, _, err := net.SplitHostPort(reqHost); err == nil {
		host = hh
	}
	if p := u.Port(); p != "" {
		u.Host = net.JoinHostPort(host, p)
	} else {
		u.Host = host
	}
	return u.String()
}
