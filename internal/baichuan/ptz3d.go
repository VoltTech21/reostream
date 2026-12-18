package baichuan

import (
	"context"
	"encoding/xml"
	"fmt"
)

// Ptz3DLocation asks the camera to centre on a box in its picture and zoom
// to fit it (message 445), the "click to zoom" of Reolink's apps. x and y
// are the box's top left and w, h its size, all as fractions of the
// picture; the firmware multiplies them by the stream size itself and
// works out the pan, tilt and zoom from where the camera is now. A box
// the size of the view (w = h = 1) pans and tilts without zooming. Firmware
// that has it lists supportPtz3DLocation in GetAbility (RLC-823A 16X,
// 823S1/S2, P840/P850/W840); the body is as the 823A's own web page sends
// it, confirmed on the emulated 823A (12-04).
func (c *Conn) Ptz3DLocation(ctx context.Context, x, y, w, h float64, speed int) error {
	return c.ptzWrite(ctx, MsgIDSet3dLocation, "3d location", ptz3DBody(c.opts.Channel, x, y, w, h, speed))
}

// PtzZoomTo moves the zoom lens to pos, in the range PtzZoomRange reads
// (message 295). Body from a Reolink app capture (TrackMix, 11-06).
func (c *Conn) PtzZoomTo(ctx context.Context, pos int) error {
	return c.ptzWrite(ctx, MsgIDZoomFocusStart, "zoom to", zoomToBody(c.opts.Channel, pos))
}

// PtzPosition reads where the pan and tilt motors are, in motor steps
// (message 433). -1 is a camera that does not know yet: its motors have
// not been through their self check.
func (c *Conn) PtzPosition(ctx context.Context) (pan, tilt int, err error) {
	doc, status, err := ReadConfig(ctx, c, MsgIDGetPtzCurPos)
	if err != nil {
		return 0, 0, fmt.Errorf("baichuan: ptz position: %w", err)
	}
	if status != 200 && status != 0 {
		return 0, 0, &PtzRefused{What: "ptz position", Status: int(status)}
	}
	return parsePtzPosition(doc)
}

func (c *Conn) ptzWrite(ctx context.Context, id uint32, what, body string) error {
	if err := c.SetConfig(id, []byte(body)); err != nil {
		return fmt.Errorf("baichuan: %s: %w", what, err)
	}
	if _, status, err := awaitReply(ctx, c, id); err != nil {
		return fmt.Errorf("baichuan: %s: awaiting ack: %w", what, err)
	} else if status != 0 && status != 200 {
		return &PtzRefused{What: what, Status: int(status)}
	}
	return nil
}

func clampF(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func ptz3DBody(channel int, x, y, w, h float64, speed int) string {
	if speed < 1 {
		speed = 1
	}
	if speed > 64 {
		speed = 64
	}
	return fmt.Sprintf("<?xml version=\"1.0\" encoding=\"UTF-8\" ?>\n<body>\n<Ptz3DLocation version=\"1.1\">\n<channelId>%d</channelId>\n<topLeftX>%.4f</topLeftX>\n<topLeftY>%.4f</topLeftY>\n<width>%.4f</width>\n<height>%.4f</height>\n<speed>%d</speed>\n<streamType>mainStream</streamType>\n</Ptz3DLocation>\n</body>\n",
		channel, clampF(x, -1, 1), clampF(y, -1, 1), clampF(w, 0.01, 1), clampF(h, 0.01, 1), speed)
}

func zoomToBody(channel, pos int) string {
	return fmt.Sprintf("<?xml version=\"1.0\" encoding=\"UTF-8\" ?>\n<body>\n<StartZoomFocus version=\"1.1\">\n<channelId>%d</channelId>\n<command>zoomPos</command>\n<movePos>%d</movePos>\n</StartZoomFocus>\n</body>\n",
		channel, pos)
}

func parsePtzPosition(doc []byte) (pan, tilt int, err error) {
	var d struct {
		Pan  int `xml:"ptzCurPos>pPos"`
		Tilt int `xml:"ptzCurPos>tPos"`
	}
	if err := xml.Unmarshal(doc, &d); err != nil {
		return 0, 0, fmt.Errorf("baichuan: ptz position: %w", err)
	}
	return d.Pan, d.Tilt, nil
}
