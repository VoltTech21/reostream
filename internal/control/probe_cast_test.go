package control

import (
	"context"
	"net"
	"testing"
)

// A Google Cast device answers port 9000 with a TLS alert and hangs up; the
// search must leave it out rather than list it as a camera (#74).
func TestProbeLeavesOutACastDevice(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 512)
			c.Read(buf)
			c.Write([]byte{0x15, 0x03, 0x01, 0x00, 0x02, 0x02, 0x46})
			c.Close()
		}
	}()
	rep := probeCamera(context.Background(), ln.Addr().String(), "admin", "x")
	if !rep.NotReolink {
		t.Fatalf("NotReolink false: %+v", rep)
	}
}
