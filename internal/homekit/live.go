package homekit

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/brutella/hap/accessory"
	"github.com/pion/rtcp"
	pionrtp "github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/srtp/v3"

	"github.com/VoltTech21/reostream/internal/frames"
)

// Live video, step 2 of #32. The Home app writes SetupEndpoints (where it
// listens and the SRTP keys), reads back where reostream sends from, then
// writes SelectedRTPStreamConfiguration with start or end. In between,
// reostream sends the camera's stream as it comes, H.264 passed through,
// never transcoded: the resolution and bitrate the Home app asks for are
// not honoured, which is how passthrough bridges run.

// Feed subscribes to a camera stream's access units in process: marshaled
// frames.Record values, the first a keyframe, until cancel. choice 0 is
// the camera's first choice for live view; a session that finds it H.265
// asks for 1, and so on, until ok is false.
type Feed func(camera string, choice int) (records <-chan []byte, cancel func(), ok bool)

const (
	// defaultMTU is the RTP packet size when the Home app names none; it
	// is what iOS asks for on Wi-Fi.
	defaultMTU = 1378
	// rtcpSilence ends a stream the Home app has stopped reporting on: it
	// sends receiver reports every few seconds while it watches, and a
	// phone that walks out of range never sends the end command.
	rtcpSilence = 30 * time.Second
	// senderReportEvery is how often reostream tells the Home app where its
	// RTP clock stands.
	senderReportEvery = 2 * time.Second
)

// tlv8 command types in SelectedRTPStreamConfiguration.
const (
	cmdEnd     = 0
	cmdStart   = 1
	cmdSuspend = 2
	cmdResume  = 3
)

// liveCamera holds one camera's streaming sessions.
type liveCamera struct {
	name  string
	feed  Feed
	mu    sync.Mutex
	setup map[string]*liveSession // by session id, set up or running
	last  []byte                  // the latest SetupEndpoints answer
}

// attachLive wires the camera's stream management to its sessions.
func attachLive(cam *accessory.Camera, name string, feed Feed) *liveCamera {
	lc := &liveCamera{name: name, feed: feed, setup: map[string]*liveSession{}}
	sm := cam.StreamManagement1
	sm.SetupEndpoints.SetValueRequestFunc = func(v interface{}, r *http.Request) (interface{}, int) {
		b, err := tlvValue(v)
		if err == nil {
			err = lc.setupEndpoints(b)
		}
		if err != nil {
			log.Printf("homekit: %s: stream setup: %v", name, err)
			return nil, -70402
		}
		return nil, 0
	}
	sm.SetupEndpoints.ValueRequestFunc = func(*http.Request) (interface{}, int) {
		lc.mu.Lock()
		defer lc.mu.Unlock()
		return base64.StdEncoding.EncodeToString(lc.last), 0
	}
	sm.SelectedRTPStreamConfiguration.SetValueRequestFunc = func(v interface{}, r *http.Request) (interface{}, int) {
		b, err := tlvValue(v)
		if err == nil {
			err = lc.selectStream(b)
		}
		if err != nil {
			log.Printf("homekit: %s: stream: %v", name, err)
			return nil, -70402
		}
		return nil, 0
	}
	return lc
}

func tlvValue(v interface{}) ([]byte, error) {
	s, ok := v.(string)
	if !ok {
		return nil, fmt.Errorf("value is %T, not base64", v)
	}
	return base64.StdEncoding.DecodeString(s)
}

// stopAll ends every session, when the bridge stops.
func (lc *liveCamera) stopAll() {
	lc.mu.Lock()
	ss := lc.setup
	lc.setup = map[string]*liveSession{}
	lc.mu.Unlock()
	for _, s := range ss {
		s.stop("reostream stopping")
	}
}

// setupEndpoints answers a SetupEndpoints write: a socket on the address
// the controller reaches, and the controller's own keys back, so one key
// pair serves both directions.
func (lc *liveCamera) setupEndpoints(req []byte) error {
	t := parseTLV(req)
	id := t.get(1)
	addr := parseTLV(t.get(3))
	video := parseTLV(t.get(4))
	if len(id) == 0 {
		return errors.New("no session id")
	}
	ip := net.ParseIP(string(addr.get(2)))
	vport := int(addr.u16(3))
	if ip == nil || vport == 0 {
		return fmt.Errorf("controller address %q port %d", addr.get(2), vport)
	}
	key, salt := video.get(2), video.get(3)
	if video.byte(1) != 0 || len(key) != 16 || len(salt) != 14 {
		return fmt.Errorf("video crypto suite %d with a %d byte key: only AES_CM_128_HMAC_SHA1_80 is offered", video.byte(1), len(key))
	}
	local, err := localIPFor(ip)
	if err != nil {
		return err
	}
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: local})
	if err != nil {
		return err
	}
	// Audio is not sent, but the answer must name a port for it; a socket
	// that nothing reads keeps the port reostream's own.
	aconn, err := net.ListenUDP("udp", &net.UDPAddr{IP: local})
	if err != nil {
		conn.Close()
		return err
	}
	var ssrc [4]byte
	rand.Read(ssrc[:])
	s := &liveSession{
		camera: lc.name,
		id:     string(id),
		conn:   conn,
		aconn:  aconn,
		peer:   &net.UDPAddr{IP: ip, Port: vport},
		key:    key,
		salt:   salt,
		ssrc:   binary.BigEndian.Uint32(ssrc[:]) | 1,
		done:   make(chan struct{}),
	}

	version := byte(0)
	if ip.To4() == nil {
		version = 1
	}
	var w tlvWriter
	w.add(1, id)
	w.add(2, []byte{0})
	var a tlvWriter
	a.add(1, []byte{version})
	a.add(2, []byte(local.String()))
	a.add(3, le16(conn.LocalAddr().(*net.UDPAddr).Port))
	a.add(4, le16(aconn.LocalAddr().(*net.UDPAddr).Port))
	w.add(3, a.bytes())
	w.add(4, t.get(4))
	w.add(5, t.get(5))
	w.add(6, le32(s.ssrc))
	var assrc [4]byte
	rand.Read(assrc[:])
	w.add(7, assrc[:])

	lc.mu.Lock()
	if old := lc.setup[s.id]; old != nil {
		defer old.stop("set up again")
	}
	lc.setup[s.id] = s
	lc.last = w.bytes()
	lc.mu.Unlock()
	return nil
}

// selectStream starts or ends a session the controller set up.
func (lc *liveCamera) selectStream(req []byte) error {
	t := parseTLV(req)
	cmd := parseTLV(t.get(1))
	id := string(cmd.get(1))
	lc.mu.Lock()
	s := lc.setup[id]
	if s != nil && (cmd.byte(2) == cmdEnd) {
		delete(lc.setup, id)
	}
	lc.mu.Unlock()
	if s == nil {
		if cmd.byte(2) == cmdEnd {
			return nil
		}
		return errors.New("command for a session that was never set up")
	}
	switch cmd.byte(2) {
	case cmdStart:
		rtpp := parseTLV(parseTLV(t.get(2)).get(4))
		pt := rtpp.byte(1)
		if pt == 0 {
			pt = 99
		}
		mtu := int(rtpp.u16(5))
		if mtu < 200 || mtu > 1500 {
			mtu = defaultMTU
		}
		s.started = time.Now()
		go lc.run(s, pt, mtu)
	case cmdEnd:
		s.stop("the Home app ended it")
	case cmdSuspend:
		s.paused.Store(true)
	case cmdResume:
		s.paused.Store(false)
	}
	return nil
}

func (lc *liveCamera) run(s *liveSession, pt uint8, mtu int) {
	reason := s.send(lc.feed, pt, mtu)
	lc.mu.Lock()
	if lc.setup[s.id] == s {
		delete(lc.setup, s.id)
	}
	lc.mu.Unlock()
	s.stop(reason)
}

// liveSession is one controller watching one camera.
type liveSession struct {
	camera    string
	id        string
	conn      *net.UDPConn
	aconn     *net.UDPConn
	peer      *net.UDPAddr
	key, salt []byte
	ssrc      uint32
	paused    atomic.Bool
	heard     atomic.Int64 // unix nanos of the last SRTCP from the controller
	started   time.Time
	once      sync.Once
	done      chan struct{}
}

func (s *liveSession) stop(reason string) {
	s.once.Do(func() {
		close(s.done)
		s.conn.Close()
		s.aconn.Close()
		if !s.started.IsZero() {
			log.Printf("homekit: %s: live view to %s ended after %s: %s", s.camera, s.peer.IP, time.Since(s.started).Round(time.Second), reason)
		}
	})
}

// send streams until the session ends, and says why it did.
func (s *liveSession) send(feed Feed, pt uint8, mtu int) string {
	if feed == nil {
		return "no video source"
	}
	choice := 0
	records, cancel, ok := feed(s.camera, choice)
	if !ok {
		return "the camera has no stream reostream can send"
	}
	defer func() { cancel() }()
	out, err := srtp.CreateContext(s.key, s.salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return err.Error()
	}
	in, err := srtp.CreateContext(s.key, s.salt, srtp.ProtectionProfileAes128CmHmacSha1_80)
	if err != nil {
		return err.Error()
	}
	s.heard.Store(time.Now().UnixNano())
	log.Printf("homekit: %s: live view to %s", s.camera, s.peer.IP)
	go s.listen(in)

	var (
		pay       codecs.H264Payloader
		seq       = uint16(randU32())
		ts        = randU32()
		lastMicro uint32
		first     = true
		packets   uint32
		octets    uint32
		buf       []byte
	)
	report := time.NewTicker(senderReportEvery)
	defer report.Stop()
	for {
		select {
		case <-s.done:
			return "stopped"
		case <-report.C:
			if time.Since(time.Unix(0, s.heard.Load())) > rtcpSilence {
				return fmt.Sprintf("nothing heard from the Home app in %s", rtcpSilence)
			}
			sr := rtcp.SenderReport{SSRC: s.ssrc, NTPTime: ntpTime(time.Now()), RTPTime: ts, PacketCount: packets, OctetCount: octets}
			if raw, err := sr.Marshal(); err == nil {
				if enc, err := out.EncryptRTCP(nil, raw, nil); err == nil {
					s.conn.WriteToUDP(enc, s.peer)
				}
			}
		case b, open := <-records:
			if !open {
				return "the camera stream closed"
			}
			rec, err := frames.ReadRecord(bytes.NewReader(b))
			if err != nil || (rec.Kind != frames.KindKey && rec.Kind != frames.KindInter) {
				continue
			}
			if rec.Codec != frames.CodecH264 {
				// A camera whose sub stream is H.265 may still have an
				// H.264 main stream; nothing has been sent yet, so the
				// switch is invisible to the Home app.
				cancel()
				choice++
				if records, cancel, ok = feed(s.camera, choice); !ok {
					cancel = func() {}
					return "every stream the camera runs is H.265, and HomeKit plays only H.264; set its sub stream to H.264 in the camera's Encoding settings"
				}
				log.Printf("homekit: %s: that stream is H.265; sending the next one", s.camera)
				first = true
				continue
			}
			if first {
				first = false
			} else {
				ts += rtpTicks(rec.Micros - lastMicro)
			}
			lastMicro = rec.Micros
			if s.paused.Load() {
				continue
			}
			// The packet on the wire is the RTP header, the payload and the
			// 10 byte SRTP tag; the MTU is for all of it.
			payloads := pay.Payload(uint16(mtu-12-10), rec.Payload)
			for i, p := range payloads {
				pkt := pionrtp.Packet{
					Header: pionrtp.Header{
						Version:        2,
						Marker:         i == len(payloads)-1,
						PayloadType:    pt,
						SequenceNumber: seq,
						Timestamp:      ts,
						SSRC:           s.ssrc,
					},
					Payload: p,
				}
				seq++
				raw, err := pkt.Marshal()
				if err != nil {
					continue
				}
				buf, err = out.EncryptRTP(buf[:0], raw, &pkt.Header)
				if err != nil {
					continue
				}
				if _, err := s.conn.WriteToUDP(buf, s.peer); err != nil {
					return "sending: " + err.Error()
				}
				packets++
				octets += uint32(len(p))
			}
		}
	}
}

// listen reads the controller's SRTCP: it is how a session that is still
// wanted is told from one that is not.
func (s *liveSession) listen(in *srtp.Context) {
	b := make([]byte, 1500)
	for {
		n, from, err := s.conn.ReadFromUDP(b)
		if err != nil {
			return
		}
		if !from.IP.Equal(s.peer.IP) {
			continue
		}
		if _, err := in.DecryptRTCP(nil, b[:n], nil); err == nil {
			s.heard.Store(time.Now().UnixNano())
		}
	}
}

// rtpTicks turns the camera's microsecond step into 90 kHz ticks. A step
// over two seconds is a gap or a camera clock that started over, and is
// sent as one frame's worth so the picture does not freeze waiting for it.
func rtpTicks(micros uint32) uint32 {
	if micros > 2_000_000 {
		return 90000 / 15
	}
	return uint32(uint64(micros) * 90 / 1000)
}

func ntpTime(t time.Time) uint64 {
	const unixToNTP = 2208988800
	secs := uint64(t.Unix()) + unixToNTP
	frac := uint64(t.Nanosecond()) << 32 / 1e9
	return secs<<32 | frac
}

func randU32() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// localIPFor is the address of this host the controller reaches: the one
// the kernel would send from.
func localIPFor(peer net.IP) (net.IP, error) {
	c, err := net.DialUDP("udp", nil, &net.UDPAddr{IP: peer, Port: 9})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).IP, nil
}

// tlv is a parsed TLV8 value: type, then up to 255 bytes, a longer value
// split over items of the same type in a row.
type tlv []tlvItem

type tlvItem struct {
	typ byte
	val []byte
}

func parseTLV(b []byte) tlv {
	var t tlv
	for len(b) >= 2 {
		typ, n := b[0], int(b[1])
		if len(b) < 2+n {
			break
		}
		v := b[2 : 2+n]
		if k := len(t) - 1; k >= 0 && t[k].typ == typ && len(t[k].val)%255 == 0 && len(t[k].val) > 0 {
			t[k].val = append(t[k].val, v...)
		} else {
			t = append(t, tlvItem{typ, append([]byte(nil), v...)})
		}
		b = b[2+n:]
	}
	return t
}

func (t tlv) get(typ byte) []byte {
	for _, it := range t {
		if it.typ == typ {
			return it.val
		}
	}
	return nil
}

func (t tlv) byte(typ byte) byte {
	if v := t.get(typ); len(v) > 0 {
		return v[0]
	}
	return 0
}

func (t tlv) u16(typ byte) uint16 {
	v := t.get(typ)
	switch len(v) {
	case 1:
		return uint16(v[0])
	case 0:
		return 0
	}
	return binary.LittleEndian.Uint16(v)
}

type tlvWriter struct{ b []byte }

func (w *tlvWriter) add(typ byte, v []byte) {
	if len(v) == 0 {
		w.b = append(w.b, typ, 0)
		return
	}
	for len(v) > 0 {
		n := min(len(v), 255)
		w.b = append(w.b, typ, byte(n))
		w.b = append(w.b, v[:n]...)
		v = v[n:]
	}
}

func (w *tlvWriter) bytes() []byte { return w.b }

func le16(v int) []byte { return binary.LittleEndian.AppendUint16(nil, uint16(v)) }

func le32(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }
