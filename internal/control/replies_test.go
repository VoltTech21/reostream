package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/talk"
)

func TestReplyName(t *testing.T) {
	for in, want := range map[string]string{"Be right there!": "Be right there", "  leave it  at the door ": "leave it at the door", "../../etc": "etc"} {
		if got, err := replyName(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := replyName("!!!"); err == nil {
		t.Error("a name with nothing left was taken")
	}
}

func TestRepliesUploadListDelete(t *testing.T) {
	path := writeTestConfig(t, "door")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	up := func(name string, n int) map[string]any {
		resp, err := http.Post(ts.URL+"/cameras/door/replies?reply="+url.QueryEscape(name), "application/octet-stream", bytes.NewReader(make([]byte, n)))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var j map[string]any
		json.NewDecoder(resp.Body).Decode(&j)
		return j
	}
	if j := up("Be right there", 2*clipRate*2); j["ok"] != true {
		t.Fatalf("upload: %v", j)
	}
	up("Leave it at the door", 2*clipRate)
	got := s.replies("door")
	if len(got) != 2 || got[0].Name != "Be right there" || got[0].Seconds != 2 || got[1].Name != "Leave it at the door" {
		t.Fatalf("replies %+v", got)
	}
	if j := up("", 100); j["ok"] != false {
		t.Fatalf("a reply with no name was taken: %v", j)
	}
	if j := up("long", 2*clipRate*31); j["ok"] != false {
		t.Fatalf("a 31 s reply was taken: %v", j)
	}
	postForm(t, flashBrowser(t), ts.URL+"/cameras/door/replies/delete", url.Values{"reply": {"Be right there"}})
	if got := s.replies("door"); len(got) != 1 {
		t.Fatalf("after delete %+v", got)
	}
}

func TestAutoReplyIsConfigOnly(t *testing.T) {
	path := writeTestConfig(t, "door")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	postForm(t, flashBrowser(t), ts.URL+"/cameras/door/autoreply", url.Values{"reply": {"Be right there"}, "wait": {"10"}})
	if c := rawCamera(t, path, "door"); c.ReplyOnPress != "Be right there" || c.ReplyWait != 10 {
		t.Fatalf("config %+v", c)
	}
	postForm(t, flashBrowser(t), ts.URL+"/cameras/door/autoreply", url.Values{"reply": {""}})
	if c := rawCamera(t, path, "door"); c.ReplyOnPress != "" || c.ReplyWait != 0 {
		t.Fatalf("off left %+v", c)
	}
}

func TestPressPlaysOnlyWhenUnanswered(t *testing.T) {
	s := &Server{opts: Options{ConfigPath: filepath.Join(t.TempDir(), "config.toml")}}
	p := newPressReplier(s, []config.Camera{{Name: "door", ReplyOnPress: "Be right there", ReplyWait: 0}, {Name: "yard"}})
	var mu sync.Mutex
	var played []string
	p.play = func(_ context.Context, camera, path string) error {
		mu.Lock()
		played = append(played, camera+":"+filepath.Base(path))
		mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.press(ctx, "yard", time.Now()) // no rule
	p.press(ctx, "door", time.Now())
	waitFor(t, "the auto reply", func() bool { mu.Lock(); defer mu.Unlock(); return len(played) == 1 })
	mu.Lock()
	if played[0] != "door:Be right there.pcm" {
		t.Fatalf("played %v", played)
	}
	mu.Unlock()

	// Answered: a talk session opened after the press.
	q := newPressReplier(s, []config.Camera{{Name: "door2", ReplyOnPress: "x", ReplyWait: 1}})
	q.play = p.play
	q.press(ctx, "door2", time.Now().Add(-time.Hour)) // the press long before any talk
	talk.MarkOpened("door2")
	time.Sleep(1300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(played) != 1 {
		t.Fatalf("played over an answered press: %v", played)
	}
}

func TestNoFilesWithoutUploads(t *testing.T) {
	s := &Server{opts: Options{ConfigPath: filepath.Join(t.TempDir(), "config.toml")}}
	if r := s.replies("door"); r != nil {
		t.Fatal("replies out of nothing")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(s.opts.ConfigPath), "sounds")); err == nil {
		t.Fatal("reading made a sounds folder")
	}
}
