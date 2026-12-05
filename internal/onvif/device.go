package onvif

import (
	"fmt"
	"strings"
	"time"
)

func (s *Server) device(q *request) bool {
	switch q.op {
	case "GetSystemDateAndTime":
		now := time.Now().UTC()
		reply(q, fmt.Sprintf(`<tds:GetSystemDateAndTimeResponse><tds:SystemDateAndTime>`+
			`<tt:DateTimeType>NTP</tt:DateTimeType><tt:DaylightSavings>false</tt:DaylightSavings>`+
			`<tt:TimeZone><tt:TZ>UTC0</tt:TZ></tt:TimeZone>`+
			`<tt:UTCDateTime><tt:Time><tt:Hour>%d</tt:Hour><tt:Minute>%d</tt:Minute><tt:Second>%d</tt:Second></tt:Time>`+
			`<tt:Date><tt:Year>%d</tt:Year><tt:Month>%d</tt:Month><tt:Day>%d</tt:Day></tt:Date></tt:UTCDateTime>`+
			`</tds:SystemDateAndTime></tds:GetSystemDateAndTimeResponse>`,
			now.Hour(), now.Minute(), now.Second(), now.Year(), int(now.Month()), now.Day()))
	case "GetServices":
		var b strings.Builder
		b.WriteString(`<tds:GetServicesResponse>`)
		for _, sv := range []struct{ ns, path string }{{nsDevice, pathDevice}, {nsMedia, pathMedia}, {nsPTZ, pathPTZ}} {
			fmt.Fprintf(&b, `<tds:Service><tds:Namespace>%s</tds:Namespace><tds:XAddr>%s</tds:XAddr>`+
				`<tds:Version><tt:Major>2</tt:Major><tt:Minor>0</tt:Minor></tds:Version></tds:Service>`, sv.ns, esc(q.xaddr(sv.path)))
		}
		b.WriteString(`</tds:GetServicesResponse>`)
		reply(q, b.String())
	case "GetCapabilities":
		reply(q, `<tds:GetCapabilitiesResponse><tds:Capabilities>`+
			`<tt:Device><tt:XAddr>`+esc(q.xaddr(pathDevice))+`</tt:XAddr></tt:Device>`+
			`<tt:Media><tt:XAddr>`+esc(q.xaddr(pathMedia))+`</tt:XAddr><tt:StreamingCapabilities>`+
			`<tt:RTPMulticast>false</tt:RTPMulticast><tt:RTP_TCP>true</tt:RTP_TCP><tt:RTP_RTSP_TCP>true</tt:RTP_RTSP_TCP>`+
			`</tt:StreamingCapabilities></tt:Media>`+
			`<tt:PTZ><tt:XAddr>`+esc(q.xaddr(pathPTZ))+`</tt:XAddr></tt:PTZ>`+
			`</tds:Capabilities></tds:GetCapabilitiesResponse>`)
	case "GetDeviceInformation":
		v := s.Version
		if v == "" {
			v = "dev"
		}
		reply(q, `<tds:GetDeviceInformationResponse><tds:Manufacturer>reostream</tds:Manufacturer>`+
			`<tds:Model>reostream</tds:Model><tds:FirmwareVersion>`+esc(v)+`</tds:FirmwareVersion>`+
			`<tds:SerialNumber>reostream</tds:SerialNumber><tds:HardwareId>reostream</tds:HardwareId>`+
			`</tds:GetDeviceInformationResponse>`)
	default:
		return false
	}
	return true
}
