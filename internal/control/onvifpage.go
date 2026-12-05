package control

import (
	"net"
	"net/http"

	"github.com/VoltTech21/reostream/internal/config"
)

// onvifView is what the PTZ tab says about Frigate steering the camera
// through reostream's ONVIF (docs/design/onvif-ptz.md).
type onvifView struct {
	On         bool
	Host, Port string
	// Known is reostream having read the camera's PTZ facts; Autotrack is
	// the camera taking the moves Frigate's autotracking needs.
	Known, Autotrack bool
	// Sleeps is a battery camera, whose Live tab leaves presets unread.
	Sleeps bool
}

func (s *Server) onvifViewFor(r *http.Request, cam Camera) onvifView {
	cfg, err := config.Load(s.opts.ConfigPath)
	if err != nil || cfg.ONVIF == nil {
		return onvifView{}
	}
	v := onvifView{On: true, Host: pageHost(r), Port: "8563", Sleeps: cam.Sleeps()}
	if _, p, err := net.SplitHostPort(cfg.ONVIF.ListenAddr()); err == nil {
		v.Port = p
	}
	if f, ok := s.ptzFactsFor(cam.Name); ok {
		v.Known = true
		v.Autotrack = f.Location3D && f.PanTilt && !cam.Sleeps() && cam.Channel == 0
	}
	return v
}
