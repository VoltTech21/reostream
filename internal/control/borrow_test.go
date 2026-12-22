package control

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/fakecam"
)

// A camera that allows one connection resets the page's own login while its
// streams hold the one it allows, so every setting was refused (#44). The
// page borrows the streams' connection instead.
func TestThePageBorrowsAOneConnectionCamerasConnection(t *testing.T) {
	cfg := "listen = \"0.0.0.0:8560\"\n\n[control]\nlisten = \"0.0.0.0:8562\"\nallow_no_password = true\n" +
		"\n[[camera]]\nname = \"d800\"\naddress = \"192.0.2.10\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\none_connection = true\n" +
		"\n[[camera]]\nname = \"plain\"\naddress = \"192.0.2.11\"\nusername = \"admin\"\npassword = \"\"\nstreams = [\"main\"]\n"
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	cam := fakecam.New(t, loginHandshake(testProbeNonce, testProbeDeviceInfo))
	var asked []string
	lend := true
	borrow := func(ctx context.Context, addr string, opts baichuan.Options) (*baichuan.Conn, error) {
		asked = append(asked, addr+" "+opts.Username)
		if !opts.OneConnection {
			t.Errorf("borrow asked without OneConnection")
		}
		if !lend {
			return nil, baichuan.ErrNothingToBorrow
		}
		return baichuan.Dial(ctx, cam.Addr(), baichuan.Options{})
	}
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path, Borrow: borrow, CGIDial: noCGIDial})

	d800, err := s.byName("d800")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := s.dialCamera(ctx, d800)
	if err != nil {
		t.Fatalf("dial d800: %v", err)
	}
	conn.Close()
	if len(asked) != 1 || asked[0] != "192.0.2.10 admin" {
		t.Fatalf("borrow asked %q, want once for 192.0.2.10 as admin", asked)
	}

	// Nothing streaming: the page dials the camera as before.
	lend = false
	short, cancelShort := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancelShort()
	if _, err := s.dialCamera(short, d800); errors.Is(err, baichuan.ErrNothingToBorrow) || err == nil {
		t.Fatalf("with nothing to borrow: err %v, want the dial's own failure", err)
	}

	plain, err := s.byName("plain")
	if err != nil {
		t.Fatal(err)
	}
	asked = nil
	short2, cancel2 := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel2()
	_, _ = s.dialCamera(short2, plain)
	if len(asked) != 0 {
		t.Fatalf("borrow asked for a camera without one_connection: %q", asked)
	}
}
