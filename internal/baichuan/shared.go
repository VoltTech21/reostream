package baichuan

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// Shared runs many streams over one connection to an NVR or Home Hub.
//
// A recorder counts sessions, not streams: an RLN8-410 holds about ten
// connections and resets the eleventh and twelfth during login, so one
// connection per stream fits only half of an eight camera recorder. The
// Reolink app opens every channel it shows over a single connection, and
// the recorder allows it: measured on the RLN8-410 (firmware 3.5.1.368,
// 2026-10-28), ten sub stream previews on one connection all ran at the
// camera's full 15 fps, and channel 1's main and sub ran side by side at
// 25 and 15 fps.
//
// The recorder echoes each preview request's encryption offset on every
// media message it sends for it, so the offset's channel and stream bytes
// say which preview a message belongs to (see StartVideoOn). Two requests
// for the same channel and stream are both served, as two copies of the
// same picture told apart only by the request counter, so Shared asks for
// each channel and stream once and hands its messages to every reader of
// it: a TrackMix's main and zoom streams behind an NVR are the same
// channel 1 main stream, and are fetched once.
//
// Once a preview has had one message carrying its own request's counter
// byte, so the device is known to echo it, a message is handed on only if
// it carries that counter. A recorder can send a preview that
// no reader asked for, or no longer does: behind an RLN8-410 (#49) a
// camera that dropped and came back had its sub stream's readers handed
// its main stream as well, at once, in the same channel and stream bytes.
// Matching the channel and stream alone let that through. The echo is
// proven on cameras (testdata/stream_s2c.bin); a device that does not echo
// it never matches, and is read by channel and stream alone as before.
//
// The recorder can also get stuck serving a stream's old requests and not
// its current one (#62, an RLN8-410): while a channel was dark, each retry
// left a request there; when the channel came back the recorder served
// those, and answered the current request with its status reply only.
// Every frame was another request's, and stopping and asking again did
// not change that, so the channel stayed dark for three hours until a
// restart opened a new connection. When a preview has had no media of its
// own for strayReset while its channel and stream arrive for other
// requests, the connection is closed, which ends every reader on it, and
// they start again on a new one, as a restart would.
//
// Shared pings the connection itself; a reader's own Ping does nothing.
type Shared struct {
	conn *Conn
	sup  Support
	// supErr is why sup could not be read, if it could not.
	supErr error

	mu       sync.Mutex
	previews map[previewKey]*preview
	handle   int
	// strays are the offsets of previews nobody here asked for that have
	// been logged, so each is logged once.
	strays map[uint32]bool
	closed bool
	err    error

	done chan struct{}

	// lent are the connections lend gave out and not yet had back; demux
	// passes each of them every message that is not video.
	lent map[*Conn]struct{}

	// onIdle is told when the last preview closes, so whatever holds this
	// connection can decide whether to close it. See Pool.
	onIdle func(*Shared)
}

// previewKey is what a recorder's media message says about the preview it
// belongs to: the low two bytes of its encryption offset.
type previewKey struct{ channel, stream byte }

type preview struct {
	channel, handle int
	// counter is the counter byte of the request that started it, and
	// echoed whether a message carrying it has arrived.
	counter byte
	echoed  bool
	// fed is when the preview was asked for or last had media of its
	// own, whichever is later.
	fed     time.Time
	stream  string
	readers map[*Sub]bool
	// info is the stream's last info packet. The recorder sends one when
	// a preview starts and not again, and it carries the picture size
	// that a sink configures a decoder with, so a reader that joins a
	// preview already running is handed this one first.
	info *Message
}

// maxStrays bounds how many stray previews one connection logs.
const maxStrays = 64

// sharedQueue is each reader's buffer, the same depth Conn gives its one
// reader.
const sharedQueue = 256

// stallTimeout is how long one reader may keep its buffer full before it is
// dropped. One goroutine hands every stream on the connection its
// messages, so a reader that stops reading would otherwise stall every
// other camera on the recorder with it. A healthy reader drains a full
// buffer in milliseconds; a var so a test can shorten it.
var stallTimeout = 2 * time.Second

// strayReset is how long a preview may go without media of its own while
// the recorder sends its channel and stream for other requests, before the
// connection is dropped and opened again (#62). A var so a test can
// shorten it.
var strayReset = 10 * time.Second

// staleRejoin is how long a preview may go without media of its own before
// a reader joining it asks the recorder for it again, for every reader on
// it (#31). Each reader's media watchdog fails and retries on its own
// clock, so with several on one preview (extern, zoom and zoom_sub are one
// preview behind a recorder) one of them is always holding it, and a
// request the recorder will never serve was otherwise never replaced. A var
// so a test can shorten it.
var staleRejoin = 10 * time.Second

// sharedPingInterval matches the cadence a stream pings its own connection
// at (internal/stream's pingInterval).
var sharedPingInterval = 10 * time.Second

// ErrSharedClosed is a subscription to a Shared whose connection has ended.
var ErrSharedClosed = errors.New("baichuan: shared connection closed")

// ErrReaderStalled ends a reader that stopped taking its messages; see
// stallTimeout.
var ErrReaderStalled = errors.New("baichuan: reader fell behind the shared connection and was dropped")

// NewShared takes over conn, which must have just been dialed and have
// nothing streaming yet. sup and supErr are the recorder's Support read,
// made before the connection is shared, since a read's reply cannot be told
// apart from any other once many readers share the connection.
func NewShared(conn *Conn, sup Support, supErr error) *Shared {
	s := &Shared{
		conn:     conn,
		sup:      sup,
		supErr:   supErr,
		previews: map[previewKey]*preview{},
		strays:   map[uint32]bool{},
		lent:     map[*Conn]struct{}{},
		done:     make(chan struct{}),
	}
	go s.demux()
	go s.ping()
	return s
}

// DeviceInfo is the recorder's login reply (see Conn.DeviceInfo).
func (s *Shared) DeviceInfo() []byte { return s.conn.DeviceInfo() }

// Previews is how many distinct streams the connection is carrying.
func (s *Shared) Previews() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.previews)
}

// has reports whether the connection already carries channel's stream.
func (s *Shared) has(channel int, stream string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.previews[previewKey{byte(channel), StreamID(stream)}]
	return ok
}

// Closed reports whether the connection has ended.
func (s *Shared) Closed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Done closes when the connection ends.
func (s *Shared) Done() <-chan struct{} { return s.done }

// Subscribe starts reading one channel's stream: StreamMain, StreamSub or
// StreamExtern. The stream is asked for only if no other reader on this
// connection already has it.
func (s *Shared) Subscribe(channel int, stream string) (*Sub, error) {
	key := previewKey{byte(channel), StreamID(stream)}
	sub := &Sub{s: s, key: key, msgs: make(chan Message, sharedQueue), quit: make(chan struct{})}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrSharedClosed
	}
	p := s.previews[key]
	if p == nil {
		// Handles only have to be distinct within the connection; the
		// stop message names the one its start used.
		s.handle++
		p = &preview{channel: channel, handle: s.handle, stream: stream, readers: map[*Sub]bool{}}
		counter, err := s.conn.startVideoOn(channel, p.handle, stream)
		if err != nil {
			return nil, fmt.Errorf("baichuan: start channel %d %s: %w", channel, stream, err)
		}
		p.counter = counter
		p.fed = time.Now()
		s.previews[key] = p
		// The first reader sees the preview from its first message.
		sub.synced = true
	} else if time.Since(p.fed) >= staleRejoin {
		if err := s.reask(p); err != nil {
			return nil, err
		}
	} else if p.info != nil {
		// The buffer is new and empty, and demux cannot see this reader
		// until the lock is released, so this cannot block.
		sub.msgs <- *p.info
	}
	p.readers[sub] = true
	return sub, nil
}

// reask stops p's request and asks for the stream again under a new handle,
// keeping its readers, who each wait for the new request's first keyframe.
// The caller holds s.mu.
func (s *Shared) reask(p *preview) error {
	log.Printf("baichuan: nothing for channel %d %s in %s; asking the recorder for it again", p.channel, p.stream, staleRejoin)
	_ = s.conn.StopVideoOn(p.channel, p.handle, p.stream)
	s.handle++
	counter, err := s.conn.startVideoOn(p.channel, s.handle, p.stream)
	if err != nil {
		return fmt.Errorf("baichuan: start channel %d %s: %w", p.channel, p.stream, err)
	}
	p.handle, p.counter, p.echoed, p.fed, p.info = s.handle, counter, false, time.Now(), nil
	for r := range p.readers {
		r.synced = false
	}
	return nil
}

// unsubscribe removes sub, stopping its stream if nobody else reads it.
func (s *Shared) unsubscribe(sub *Sub) {
	s.mu.Lock()
	p := s.previews[sub.key]
	if p == nil || !p.readers[sub] {
		s.mu.Unlock()
		return
	}
	delete(p.readers, sub)
	if len(p.readers) == 0 {
		delete(s.previews, sub.key)
		if !s.closed {
			_ = s.conn.StopVideoOn(p.channel, p.handle, p.stream)
		}
	}
	idle := len(s.previews) == 0 && !s.closed
	s.mu.Unlock()
	if idle && s.onIdle != nil {
		s.onIdle(s)
	}
}

// closeIfIdle closes the connection if nothing is streaming on it, and
// reports whether it did.
func (s *Shared) closeIfIdle() bool {
	s.mu.Lock()
	if len(s.previews) > 0 || s.closed {
		s.mu.Unlock()
		return false
	}
	s.closed = true
	s.mu.Unlock()
	_ = s.conn.Close()
	return true
}

// Close ends the connection and every reader on it.
func (s *Shared) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	return s.conn.Close()
}

// Err is why the connection ended, once it has.
func (s *Shared) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *Shared) ping() {
	t := time.NewTicker(sharedPingInterval)
	defer t.Stop()
	for {
		select {
		case <-s.done:
			return
		case <-t.C:
			if s.conn.Ping() != nil {
				// The read side sees the same failure and ends the
				// connection; nothing more to do here.
				return
			}
		}
	}
}

// demux hands each media message to the readers of its preview, and ends
// every reader when the connection ends.
//
// Anything that is not a media message is dropped: the recorder pushes
// status documents for all its channels (floodlights, channel states) that
// no stream reads, and a config read's reply would need a reader that
// asked for it, which no stream on a shared connection does.
func (s *Shared) demux() {
	for m := range s.conn.Messages() {
		if m.Header.MsgID != MsgIDVideo {
			s.toLent(m)
			continue
		}
		key := previewKey{byte(m.Header.EncOffset), byte(m.Header.EncOffset >> 8)}
		s.mu.Lock()
		p := s.previews[key]
		if p == nil {
			// The tail of a stream just stopped.
			s.mu.Unlock()
			continue
		}
		if counter := byte(m.Header.EncOffset >> 16); counter == p.counter {
			p.echoed = true
		} else if p.echoed {
			// Not this preview's request: see the type's comment.
			off := m.Header.EncOffset &^ 0xff000000
			if !s.strays[off] && len(s.strays) < maxStrays {
				s.strays[off] = true
				log.Printf("baichuan: the recorder is sending channel %d %s for a request that is not this stream's (counter %d, ours %d); ignoring it",
					p.channel, p.stream, counter, p.counter)
			}
			stuck := len(m.Payload) > 0 && !s.closed && time.Since(p.fed) >= strayReset
			if stuck {
				log.Printf("baichuan: nothing for channel %d %s's own request in %s while the recorder sends it for others; opening a new connection to the recorder",
					p.channel, p.stream, strayReset)
			}
			s.mu.Unlock()
			if stuck {
				// demux then sees the connection end, and ends every
				// reader on it.
				_ = s.Close()
			}
			continue
		}
		if len(m.Payload) > 0 {
			p.fed = time.Now()
		}
		isInfo := m.StartsPacket && (match(m.Payload, magicInfoV1) || match(m.Payload, magicInfoV2))
		if isInfo {
			mm := m
			p.info = &mm
		}
		var to []*Sub
		for r := range p.readers {
			switch {
			case r.synced:
			case len(m.Payload) == 0 || isInfo:
				// A status reply, or the picture size: a reader still
				// waiting to start wants both.
			case m.StartsPacket:
				// A reader that joined partway through a packet starts
				// at the next one, and its own depacketizer skips to a
				// keyframe. Waiting here for a message that opens with
				// one never ends on a device that packs packets into a
				// message, audio before the keyframe, as the #23 camera
				// does. zoom_sub joining zoom's picture behind an RLN36
				// got nothing for 15 hours while zoom streamed (#31); no
				// capture says that recorder packs, but a joiner should
				// not depend on it.
				r.synced = true
			default:
				continue
			}
			to = append(to, r)
		}
		s.mu.Unlock()
		for _, r := range to {
			if !r.deliver(m) {
				s.drop(r)
			}
		}
	}

	err := s.conn.Err()
	if err == nil {
		err = ErrSharedClosed
	}
	s.mu.Lock()
	s.closed = true
	s.err = err
	var readers []*Sub
	for _, p := range s.previews {
		for r := range p.readers {
			readers = append(readers, r)
		}
	}
	s.previews = map[previewKey]*preview{}
	lent := s.lent
	s.lent = map[*Conn]struct{}{}
	s.mu.Unlock()
	for _, r := range readers {
		r.end(err)
	}
	for c := range lent {
		c.readMu.Lock()
		c.readErr = err
		c.readMu.Unlock()
		close(c.msgs)
	}
	close(s.done)
}

// drop ends a reader that stalled, leaving the rest of the connection
// running.
func (s *Shared) drop(r *Sub) {
	r.end(ErrReaderStalled)
	s.unsubscribe(r)
}

// Sub is one reader's view of one stream on a Shared connection. It offers
// the part of Conn's surface a stream reads through.
type Sub struct {
	s   *Shared
	key previewKey

	msgs chan Message
	// quit closes when the reader closes the Sub, so a delivery waiting on
	// a full buffer gives up at once rather than after stallTimeout.
	quit     chan struct{}
	quitOnce sync.Once

	// synced is guarded by s.mu, and only demux reads or writes it once
	// the Sub is subscribed.
	synced bool

	// errMu guards err; msgs is closed only by demux, after err is set.
	errMu sync.Mutex
	err   error
}

// deliver hands m to the reader, waiting up to stallTimeout for room, and
// reports false if the reader stalled.
func (r *Sub) deliver(m Message) bool {
	select {
	case r.msgs <- m:
		return true
	case <-r.quit:
		return true
	default:
	}
	t := time.NewTimer(stallTimeout)
	defer t.Stop()
	select {
	case r.msgs <- m:
		return true
	case <-r.quit:
		return true
	case <-t.C:
		return false
	}
}

// end closes the reader's channel with err. Only demux calls it, which is
// what makes the close safe: demux is also the only sender.
func (r *Sub) end(err error) {
	r.errMu.Lock()
	if r.err != nil {
		r.errMu.Unlock()
		return
	}
	r.err = err
	r.errMu.Unlock()
	close(r.msgs)
}

// Messages yields this stream's media messages. It closes when the shared
// connection ends or this reader is dropped for falling behind; Err then
// says which.
func (r *Sub) Messages() <-chan Message { return r.msgs }

// Err reports why Messages closed.
func (r *Sub) Err() error {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.err
}

// DeviceInfo is the recorder's login reply.
func (r *Sub) DeviceInfo() []byte { return r.s.DeviceInfo() }

// Support is the recorder's Support document, read once when the
// connection was opened.
func (r *Sub) Support() (Support, error) { return r.s.sup, r.s.supErr }

// Ping does nothing: the shared connection pings itself.
func (r *Sub) Ping() error { return nil }

// Close stops reading. The stream itself stops only when its last reader
// closes, and the connection stays up for the others.
func (r *Sub) Close() error {
	r.quitOnce.Do(func() { close(r.quit) })
	r.s.unsubscribe(r)
	return nil
}

// lend returns a connection that asks its questions on this one: a camera
// that allows one connection resets a second login (#44), so the page's
// settings reads and writes have to share the connection its streams use.
// It writes on the same socket and counter, gets every message that is not
// video, and closing it leaves this connection and its streams running.
func (s *Shared) lend() (*Conn, error) {
	p := s.conn
	c := &Conn{
		nc: p.nc, w: p.w, opts: p.opts, nonce: p.nonce, cipher: p.cipher,
		deviceInfo: p.deviceInfo, idle: p.idle,
		msgs: make(chan Message, 256), done: make(chan struct{}),
		parent: p, lender: s,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrSharedClosed
	}
	s.lent[c] = struct{}{}
	return c, nil
}

// giveBack ends a lent connection's share of the messages.
func (s *Shared) giveBack(c *Conn) {
	s.mu.Lock()
	delete(s.lent, c)
	s.mu.Unlock()
}

// toLent passes a message that is not video to every lent connection. A
// borrower that is not reading loses it rather than holding up the video
// behind it.
func (s *Shared) toLent(m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for c := range s.lent {
		select {
		case c.msgs <- m:
		case <-c.done:
		default:
		}
	}
}
