package homekit

import (
	"strings"
	"testing"

	"github.com/pion/rtcp"
)

// A receiver report about our stream is counted, one about another SSRC is
// not, and the summary gives the loss against what was sent.
func TestPhoneReportsBecomeTheQualityLine(t *testing.T) {
	var l linkStats
	if got := l.summary("sound", 100, audioRate); !strings.Contains(got, "no reports") {
		t.Fatalf("no reports read as %q", got)
	}
	rr := &rtcp.ReceiverReport{SSRC: 9, Reports: []rtcp.ReceptionReport{
		{SSRC: 77, FractionLost: 26, TotalLost: 5, Jitter: 160},
		{SSRC: 1, FractionLost: 255, TotalLost: 999},
	}}
	b, err := rr.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	l.take(b, 77)
	got := l.summary("sound", 500, audioRate)
	if !strings.Contains(got, "500 packets, 5 lost (1.0%") || !strings.Contains(got, "jitter 10 ms") || !strings.Contains(got, "worst 10%") {
		t.Fatalf("summary %q", got)
	}
}
