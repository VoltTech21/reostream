package homekit

import (
	"fmt"
	"net"
	"sync/atomic"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/srtp/v3"
)

// What the phone says about a stream it receives. The Home app sends RTCP
// receiver reports for video and for sound every few seconds: the share of
// packets lost since the last one, the total lost, and the jitter. They are
// how reostream can tell, from its own log, whether a view played cleanly.

// lossWarn is the share of packets lost between two reports that is logged
// while the view runs: below it, speech and video hold up.
const lossWarn = 0.05

type linkStats struct {
	reports  atomic.Int64
	fraction atomic.Uint32 // lost since the last report, out of 256
	lost     atomic.Int64  // cumulative, as the phone counts it
	jitter   atomic.Uint32 // in RTP clock units
	worst    atomic.Uint32 // highest fraction seen, out of 256
}

// take records the report blocks about ssrc in one decrypted RTCP packet.
func (l *linkStats) take(plain []byte, ssrc uint32) {
	pkts, err := rtcp.Unmarshal(plain)
	if err != nil {
		return
	}
	for _, p := range pkts {
		var blocks []rtcp.ReceptionReport
		switch r := p.(type) {
		case *rtcp.ReceiverReport:
			blocks = r.Reports
		case *rtcp.SenderReport:
			blocks = r.Reports
		}
		for _, b := range blocks {
			if b.SSRC != ssrc {
				continue
			}
			l.reports.Add(1)
			l.fraction.Store(uint32(b.FractionLost))
			l.lost.Store(int64(b.TotalLost))
			l.jitter.Store(b.Jitter)
			if f := uint32(b.FractionLost); f > l.worst.Load() {
				l.worst.Store(f)
			}
		}
	}
}

// summary is one stream's line for the log: what was sent and what the
// phone said about it.
func (l *linkStats) summary(name string, sent uint32, clock int) string {
	if l.reports.Load() == 0 {
		return fmt.Sprintf("%s %d packets, no reports from the phone", name, sent)
	}
	lost := l.lost.Load()
	pct := 0.0
	if sent > 0 {
		pct = 100 * float64(lost) / float64(sent)
	}
	return fmt.Sprintf("%s %d packets, %d lost (%.1f%%, worst %.0f%% between reports), jitter %d ms",
		name, sent, lost, pct, 100*float64(l.worst.Load())/256, int(l.jitter.Load())*1000/clock)
}

// readRTCP reads a stream's SRTCP from the phone until conn closes, noting
// each report about ssrc; heard, when set, is stamped on every packet, which
// is how a view that is still wanted is told from one that is not.
func readRTCP(conn *net.UDPConn, peer net.IP, in *srtp.Context, stats *linkStats, ssrc uint32, heard *atomic.Int64) {
	b := make([]byte, 1500)
	for {
		n, from, err := conn.ReadFromUDP(b)
		if err != nil {
			return
		}
		if !from.IP.Equal(peer) {
			continue
		}
		plain, err := in.DecryptRTCP(nil, b[:n], nil)
		if err != nil {
			continue
		}
		if heard != nil {
			heard.Store(time.Now().UnixNano())
		}
		stats.take(plain, ssrc)
	}
}
