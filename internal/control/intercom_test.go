package control_test

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/VoltTech21/reostream/internal/control"
)

// The intercom page lists the cameras, and its socket opens a session on
// each ticked one and says which could not be reached. Neither camera
// answers here, so both are named in its "Talk failed".
func TestIntercomTriesEveryTickedCamera(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[control]\nlisten = \"127.0.0.1:0\"\npassword = \"hunter2hunter2xx\"\n\n" +
		"[[camera]]\nname = \"door\"\naddress = \"127.0.0.1:1\"\nstreams = [\"main\"]\n\n" +
		"[[camera]]\nname = \"yard\"\naddress = \"127.0.0.1:2\"\nstreams = [\"main\"]\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	ts := newTestServer(t, control.Options{Password: "hunter2hunter2xx", ConfigPath: path})
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.PostForm(ts.URL+"/login", url.Values{"password": {"hunter2hunter2xx"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	resp, err = c.Get(ts.URL + "/intercom")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{`value="door" checked`, `value="yard" checked`, `data-intercom="1"`} {
		if !strings.Contains(string(page), want) {
			t.Errorf("page lacks %s", want)
		}
	}

	u, _ := url.Parse(ts.URL)
	d := websocket.Dialer{Jar: jar, HandshakeTimeout: 5 * time.Second}
	ws, _, err := d.Dial("ws://"+u.Host+"/intercom/talk?rate=16000&cams=door,yard", http.Header{"Origin": {ts.URL}})
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer ws.Close()
	ws.SetReadDeadline(time.Now().Add(20 * time.Second))
	_, msg, err := ws.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	if s := string(msg); !strings.HasPrefix(s, "Talk failed") || !strings.Contains(s, "door:") || !strings.Contains(s, "yard:") {
		t.Fatalf("status %q", msg)
	}
	if _, _, err := d.Dial("ws://"+u.Host+"/intercom/talk?rate=16000&cams=nobody", http.Header{"Origin": {ts.URL}}); err == nil {
		t.Fatal("opened for a camera that does not exist")
	}
}
