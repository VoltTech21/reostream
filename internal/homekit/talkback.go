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

// TalkSound signals, a block at a time, while someone talking through a
// camera has spoken lately (talk.Listen), for a live view to fade the
// camera's sound out so the talker never hears themselves: the Home app
// only ever plays live, and the streams a recorder reads keep both
// sides.
type TalkSound func(camera string) (<-chan []int16, func())

// TalkReturn gives a camera's own sound while someone talks through it,
// from its talk return, with the talker's echo already silenced
// (talk.LiveReturn): a block of 1024 samples at 16 kHz every 64 ms, and
// nothing outside talk.
type TalkReturn func(camera string) (<-chan []int16, func())

// talkReturnFresh is how long after the last talk return block the view
// keeps playing it rather than the stream's sound: one comes every 64 ms.
const talkReturnFresh = 200 * time.Millisecond

// talkSoundHold is how long after the last block a view starts fading
// the camera's sound back in: three blocks of 64 ms, past any gap in the
// camera's sending.
const talkSoundHold = 200 * time.Millisecond

const (
	// talkVoice is the RMS at which the phone's microphone counts as
	// speech, and talkOnset how many packets of it in a row (20 ms each)
	// open the camera's speaker. A phone sends its microphone whenever
	// the button is on; at 300 a room's noise opened the speaker and muted
	// the view (12-01), where speech is well over 1000.
	talkVoice = 1000
	talkOnset = 3
)

// talkHangup closes the camera's talk session after this long without
// speech, or when the view ends. Long, because a camera pauses its own
// audio stream for about 0.7 s each time a talk session opens and again
// when it closes (the fisheye, 12-01: 688 and 782 ms): closed 3 s after the
// last word, that pause landed just after the sound had come back, in the
// middle of a conversation. Kept open, the camera's sound runs normally,
// and the next sentence goes out with no reconnect. A variable for tests.
var talkHangup = 20 * time.Second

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
	run    int // packets of speech in a row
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
	voiced := rms(pcm) >= talkVoice
	if voiced {
		t.run++
	} else {
		t.run = 0
	}
	if t.sess == nil {
		if t.run < talkOnset {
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
	if voiced {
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
