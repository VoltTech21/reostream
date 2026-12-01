package homekit

import (
	"context"
	"log"
	"math"
	"net"
	"time"

	"github.com/darui3018823/opus"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/srtp/v3"
)

// Talking from the Home app. While a view is open with its talk button
// held, the phone sends its microphone as Opus over SRTP to the same audio
// port its receiver reports reach, with the same keys. reostream decodes it
// and plays it through the camera's speaker on a talk session of its own,
// the path the page's and Frigate's talk buttons use.

// TalkSession plays sound through one camera's speaker: internal/talk's
// Session, as the RTSP back channel opens it.
type TalkSession interface {
	Write(rate int, pcm []int16) error
	Close() error
}

// Talker opens a talk session on a camera.
type Talker func(ctx context.Context, camera string) (TalkSession, error)

const (
	// talkQuiet is the RMS below which a packet is taken for silence: a
	// phone may send its microphone whenever the view is open, and only
	// speech should open the camera's speaker.
	talkQuiet = 300
)

// talkHangup closes the camera's talk session after this long without
// speech, so an open view does not hold the speaker. A variable for tests.
var talkHangup = 3 * time.Second

// readAudio reads the phone's side of the audio port until conn closes:
// its receiver reports, counted in stats, and, when talk is set, its
// microphone, played through the camera.
func readAudio(conn *net.UDPConn, peer net.IP, key, salt []byte, stats *linkStats, ssrc uint32, camera string, talk Talker) {
	rtcpIn, err := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return
	}
	rtpIn, err := srtp.CreateContext(key, salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return
	}
	var t *talkBack
	if talk != nil {
		t = &talkBack{camera: camera, open: talk}
		defer t.hangUp("the view ended")
	}
	b := make([]byte, 1500)
	for {
		conn.SetReadDeadline(time.Now().Add(time.Second))
		n, from, err := conn.ReadFromUDP(b)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			if t != nil {
				t.idle()
			}
			continue
		}
		if err != nil {
			return
		}
		if !from.IP.Equal(peer) || n < 2 {
			continue
		}
		// RTCP packet types are 200 to 204 in the second byte; an RTP
		// payload type with the marker bit set never lands there for
		// the types HomeKit uses.
		if pt := b[1]; pt >= 200 && pt <= 204 {
			if plain, err := rtcpIn.DecryptRTCP(nil, b[:n], nil); err == nil {
				stats.take(plain, ssrc)
			}
			continue
		}
		if t == nil {
			continue
		}
		plain, err := rtpIn.DecryptRTP(nil, b[:n], nil)
		if err != nil {
			continue
		}
		var pkt pionrtp.Packet
		if pkt.Unmarshal(plain) != nil || len(pkt.Payload) == 0 {
			continue
		}
		t.packet(pkt.Payload)
		t.idle()
	}
}

// talkBack is one view's talk: the decoder, and the camera's talk session
// while someone is speaking.
type talkBack struct {
	camera string
	open   Talker
	dec    *opus.Decoder
	pcm    []int16
	sess   TalkSession
	spoke  time.Time
	failed time.Time
}

func (t *talkBack) packet(payload []byte) {
	if t.dec == nil {
		d, err := opus.NewDecoder(audioRate, 1)
		if err != nil {
			return
		}
		t.dec, t.pcm = d, make([]int16, audioRate*120/1000)
	}
	n, err := t.dec.Decode(payload, t.pcm)
	if err != nil || n <= 0 {
		return
	}
	pcm := t.pcm[:n]
	if t.sess == nil {
		if rms(pcm) < talkQuiet {
			return
		}
		// A camera that refused, one with no speaker say, is not asked
		// again on every packet.
		if time.Since(t.failed) < 10*time.Second {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		sess, err := t.open(ctx, t.camera)
		cancel()
		if err != nil {
			t.failed = time.Now()
			log.Printf("homekit: %s: talk from the Home app: %v", t.camera, err)
			return
		}
		t.sess = sess
		log.Printf("homekit: %s: talk from the Home app", t.camera)
	}
	if rms(pcm) >= talkQuiet {
		t.spoke = time.Now()
	}
	if err := t.sess.Write(audioRate, pcm); err != nil {
		t.hangUp(err.Error())
	}
}

// idle hangs up once nobody has spoken for talkHangup.
func (t *talkBack) idle() {
	if t.sess != nil && time.Since(t.spoke) > talkHangup {
		t.hangUp("")
	}
}

func (t *talkBack) hangUp(why string) {
	if t.sess == nil {
		return
	}
	t.sess.Close()
	t.sess = nil
	if why != "" {
		log.Printf("homekit: %s: talk from the Home app ended: %s", t.camera, why)
	}
}

func rms(pcm []int16) float64 {
	if len(pcm) == 0 {
		return 0
	}
	var sum float64
	for _, x := range pcm {
		sum += float64(x) * float64(x)
	}
	return math.Sqrt(sum / float64(len(pcm)))
}
