package baichuan_test

import (
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakenvr"
)

// The re-ask must not leave readers stuck on a recorder that serves only the
// request made while dark (#62): they still come back.
func TestStaleReaskOnARecorderThatServesOnlyAnOldRequest(t *testing.T) {
	defer baichuan.SetStaleRejoin(200 * time.Millisecond)()
	defer baichuan.SetStrayReset(300 * time.Millisecond)()
	nvr := fakenvr.New(t, h265Capture(t))
	nvr.StuckAfterDark = true
	p := baichuan.NewPool()
	nvr.Silence(3, true)
	holder := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern)
	time.Sleep(250 * time.Millisecond)
	r := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern) // re-asks
	time.Sleep(50 * time.Millisecond)
	nvr.Silence(3, false)
	deadline := time.After(5 * time.Second)
	for _, s := range []*baichuan.Sub{holder, r} {
		got := false
		for !got {
			select {
			case m, ok := <-s.Messages():
				if !ok {
					got = true // connection reset, as #62 does: a retry starts fresh
				} else if len(m.Payload) > 0 {
					got = true
				}
			case <-deadline:
				t.Fatal("a reader neither got media nor was ended")
			}
		}
	}
	s := openSub(t, p, nvr.Addr(), 3, baichuan.StreamExtern)
	frames(t, s, 3, baichuan.StreamExtern, 3)
}
