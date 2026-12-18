package main

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/VoltTech21/reostream/internal/bcudp"
)

// cameraDialer reaches the camera the way the Reolink app would: a wired
// camera on TCP 9000, a battery camera, which keeps every TCP port
// closed, over UDP by the UID its search reply gives.
type cameraDialer struct {
	host   string
	tcp    func(ctx context.Context, addr string) (net.Conn, error)
	search func(ctx context.Context, host string) (string, error)
	udp    func(ctx context.Context, host, uid string) (net.Conn, error)

	mu  sync.Mutex
	uid string
}

func newCameraDialer(host string) *cameraDialer {
	return &cameraDialer{
		host: host,
		tcp: func(ctx context.Context, addr string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", addr)
		},
		search: func(ctx context.Context, host string) (string, error) {
			info, err := bcudp.Search(ctx, host)
			if err != nil {
				return "", err
			}
			if info.UID == "" {
				return "", fmt.Errorf("no UID in the search reply")
			}
			return info.UID, nil
		},
		udp: func(ctx context.Context, host, uid string) (net.Conn, error) { return bcudp.Dial(ctx, host, uid) },
	}
}

// dial returns a connection to the camera and "tcp" or "udp" for how.
func (d *cameraDialer) dial(ctx context.Context) (net.Conn, string, error) {
	d.mu.Lock()
	uid := d.uid
	d.mu.Unlock()
	if uid == "" {
		tctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		c, terr := d.tcp(tctx, net.JoinHostPort(d.host, "9000"))
		cancel()
		if terr == nil {
			return c, "tcp", nil
		}
		sctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		found, serr := d.search(sctx, d.host)
		cancel()
		if serr != nil {
			return nil, "", fmt.Errorf("TCP 9000: %v; battery camera search: %v", terr, serr)
		}
		d.mu.Lock()
		d.uid = found
		d.mu.Unlock()
		uid = found
	}
	// A sleeping camera wakes for the connection, which can take a while.
	uctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	c, err := d.udp(uctx, d.host, uid)
	if err != nil {
		return nil, "", fmt.Errorf("battery camera over UDP: %v", err)
	}
	return c, "udp", nil
}

// scrub blanks the camera's UID out of s, for the log.
func (d *cameraDialer) scrub(s string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.uid == "" {
		return s
	}
	return strings.ReplaceAll(s, d.uid, "(removed)")
}
