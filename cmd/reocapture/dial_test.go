package main

import (
	"context"
	"errors"
	"net"
	"testing"
)

type fakeDials struct {
	tcpErr    error
	searchUID string
	searches  int
	udp       []string // "host uid" per UDP dial
}

func (f *fakeDials) dialer() *cameraDialer {
	return &cameraDialer{
		host: "192.0.2.10",
		tcp: func(ctx context.Context, addr string) (net.Conn, error) {
			if f.tcpErr != nil {
				return nil, f.tcpErr
			}
			a, _ := net.Pipe()
			return a, nil
		},
		search: func(ctx context.Context, host string) (string, error) {
			f.searches++
			if f.searchUID == "" {
				return "", errors.New("no answer")
			}
			return f.searchUID, nil
		},
		udp: func(ctx context.Context, host, uid string) (net.Conn, error) {
			f.udp = append(f.udp, host+" "+uid)
			a, _ := net.Pipe()
			return a, nil
		},
	}
}

// A wired camera is reached on TCP 9000, as before.
func TestAWiredCameraIsReachedOverTCP(t *testing.T) {
	f := &fakeDials{searchUID: "95270000ABCDEF"}
	c, how, err := f.dialer().dial(context.Background())
	if err != nil || c == nil || how != "tcp" || len(f.udp) != 0 || f.searches != 0 {
		t.Fatalf("how=%q err=%v udp=%v searches=%d", how, err, f.udp, f.searches)
	}
}

// A battery camera keeps TCP closed; its UID comes from the UDP search,
// and the connection goes over UDP. The search runs once per run.
func TestABatteryCameraIsReachedOverUDPByItsUID(t *testing.T) {
	f := &fakeDials{tcpErr: errors.New("connection refused"), searchUID: "95270000ABCDEF"}
	d := f.dialer()
	for i := 0; i < 2; i++ {
		c, how, err := d.dial(context.Background())
		if err != nil || c == nil || how != "udp" {
			t.Fatalf("dial %d: how=%q err=%v", i, how, err)
		}
	}
	if f.searches != 1 || len(f.udp) != 2 || f.udp[0] != "192.0.2.10 95270000ABCDEF" {
		t.Fatalf("searches=%d udp=%v", f.searches, f.udp)
	}
}

// Neither way answering says so, naming both.
func TestACameraThatAnswersNeitherWayFails(t *testing.T) {
	f := &fakeDials{tcpErr: errors.New("connection refused")}
	if _, _, err := f.dialer().dial(context.Background()); err == nil {
		t.Fatal("dial succeeded with nothing answering")
	}
}

// The UID never reaches the log, even inside an error.
func TestTheUIDIsScrubbedFromLogLines(t *testing.T) {
	f := &fakeDials{tcpErr: errors.New("refused"), searchUID: "95270000ABCDEF"}
	d := f.dialer()
	d.dial(context.Background())
	if got := d.scrub("dial 95270000ABCDEF: timeout"); got != "dial (removed): timeout" {
		t.Fatalf("got %q", got)
	}
}
