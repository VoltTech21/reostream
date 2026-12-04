package control

import (
	"bytes"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
	"github.com/VoltTech21/reostream/internal/config"
	"github.com/VoltTech21/reostream/internal/hub"
	"github.com/VoltTech21/reostream/internal/server"
)

func shortTalkTail(t *testing.T) {
	old := talkTail
	talkTail = 50 * time.Millisecond
	t.Cleanup(func() { talkTail = old })
}

// waitForFile waits for path to hold want, or to be gone when want is nil.
func waitForFile(t *testing.T, path string, want []byte) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		got, err := os.ReadFile(path)
		if want == nil && os.IsNotExist(err) {
			return
		}
		if want != nil && bytes.Equal(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s holds %q (err %v), want %q", path, got, err, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// #55: talking saves the camera's sub stream from the first keyframe after
// the talker starts to talkTail after they last spoke, header first,
// exactly as a viewer gets it.
func TestTalkingSavesTheSubStream(t *testing.T) {
	shortTalkTail(t)
	sub, main := hub.New(64), hub.New(64)
	sub.SetHeader([]byte("HDR|"))
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path,
		Hubs: server.StaticHubs(map[string]*hub.Hub{"one/sub": sub, "one/main": main})})

	rec := s.startTalkRecording(Camera{Name: "one"})
	if rec == nil {
		t.Fatal("no recording started")
	}
	sub.Publish([]byte("before-key|")) // a subscriber starts at a keyframe
	sub.PublishKey([]byte("a|"), true)
	main.PublishKey([]byte("MAIN|"), true)
	sub.Publish([]byte("b|")) // the answer, inside the tail
	<-rec.done
	sub.Publish([]byte("late|"))

	clips := talkClips(path, "one")
	if len(clips) != 1 {
		t.Fatalf("got %d talk clips, want 1", len(clips))
	}
	waitForFile(t, filepath.Join(talkDir(path, "one"), clips[0].Rel), []byte("HDR|a|b|"))
}

// Talking again before the tail runs out keeps the same recording going:
// a back-and-forth is one clip, and it ends talkTail after the last word.
func TestTalkingAgainInsideTheTailIsOneConversation(t *testing.T) {
	shortTalkTail(t)
	sub := hub.New(64)
	sub.SetHeader([]byte("HDR|"))
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path,
		Hubs: server.StaticHubs(map[string]*hub.Hub{"one/sub": sub})})

	rec := s.startTalkRecording(Camera{Name: "one"})
	sub.PublishKey([]byte("a|"), true)
	// Three tails' worth of talking, a word every fifth of a tail.
	for range 15 {
		time.Sleep(talkTail / 5)
		if rec.Over() {
			t.Fatal("the recording ended while the talker was still talking")
		}
		rec.Heard()
	}
	sub.Publish([]byte("b|"))
	<-rec.done
	if !rec.Over() {
		t.Fatal("Over is false after the recording ended")
	}
	clips := talkClips(path, "one")
	if len(clips) != 1 {
		t.Fatalf("got %d talk clips, want 1", len(clips))
	}
	waitForFile(t, filepath.Join(talkDir(path, "one"), clips[0].Rel), []byte("HDR|a|b|"))
}

// A stream that sends nothing during the conversation leaves no clip.
func TestATalkWithNoPictureSavesNothing(t *testing.T) {
	shortTalkTail(t)
	sub := hub.New(64)
	sub.SetHeader([]byte("HDR|"))
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path,
		Hubs: server.StaticHubs(map[string]*hub.Hub{"one/sub": sub})})
	rec := s.startTalkRecording(Camera{Name: "one"})
	<-rec.done
	if clips := talkClips(path, "one"); len(clips) != 0 {
		t.Fatalf("an empty talk left %v", clips)
	}
	// And a camera with no stream here starts nothing at all.
	if s.startTalkRecording(Camera{Name: "two"}) != nil {
		t.Fatal("a recording started for a camera with no stream")
	}
}

// A talk recording is served from the camera's own talk folder, and only
// from there.
func TestATalkClipIsServedFromItsFolderOnly(t *testing.T) {
	path := writeTestConfig(t, "one", "two")
	dir := talkDir(path, "one")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "one_talk_20261130163100.ts"), []byte("TS"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(path), "secret.ts"), []byte("NO"), 0o644)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	get := func(cam, f string) (int, string) {
		resp, err := ts.Client().Get(ts.URL + "/cameras/" + cam + "/recordings/talk?f=" + url.QueryEscape(f))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	if code, body := get("one", "one_talk_20261130163100.ts"); code != 200 || body != "TS" {
		t.Fatalf("got %d %q, want the clip", code, body)
	}
	for _, f := range []string{"../../secret.ts", "../two/x_talk_20261130163100.ts", "/etc/passwd"} {
		if code, _ := get("one", f); code != 404 {
			t.Errorf("%s answered %d, want 404", f, code)
		}
	}
	if code, _ := get("two", "one_talk_20261130163100.ts"); code != 404 {
		t.Error("another camera's folder served the clip")
	}
}

// The Audio page's switch lands in the camera's block as record_talk and
// survives another setting being saved after it.
func TestSaveTalkIsSavedToTheConfig(t *testing.T) {
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	banner := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/one/talkrecord", url.Values{"on": {"1"}}))
	if banner.Outcome != "confirmed" {
		t.Fatalf("banner %+v", banner)
	}
	takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/one/talkgain", url.Values{"db": {"3"}}))
	c, err := config.LoadRaw(path)
	if err != nil {
		t.Fatal(err)
	}
	if !c.Cameras[0].RecordTalk || c.Cameras[0].TalkGainDB != 3 {
		t.Fatalf("saved %+v, want record_talk on and talk gain 3", c.Cameras[0])
	}
	if b := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/one/talkrecord", url.Values{"on": {"yes"}})); b.Outcome != "refused" {
		t.Errorf("on=yes: banner %+v, want refused", b)
	}
	takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/one/talkrecord", url.Values{"on": {"0"}}))
	if c, _ := config.LoadRaw(path); c.Cameras[0].RecordTalk {
		t.Error("turning it off did not stick")
	}
}

// The switch is on the Audio page of a camera that can talk, and a talk
// clip in Recordings plays from its own file.
func TestTalkRecordingShowsOnThePages(t *testing.T) {
	sup, err := baichuan.ParseSupport([]byte(`<body><Support><audioTalk>1</audioTalk></Support></body>`))
	if err != nil {
		t.Fatal(err)
	}
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "one")})
	w := httptest.NewRecorder()
	s.render(w, httptest.NewRequest("GET", "/cameras/one/settings/audio", nil), "camera.html",
		cameraPage{Title: "one", Camera: Camera{Name: "one", RecordTalk: true}, Cat: "audio", Support: &sup})
	if b := w.Body.String(); !strings.Contains(b, "/cameras/one/talkrecord") || !strings.Contains(b, `<option value="1" selected>On</option>`) {
		t.Error("no Save talk switch showing On")
	}

	day := time.Date(2026, 11, 30, 0, 0, 0, 0, time.Local)
	clip := recClip{RecordFile: baichuan.RecordFile{Start: day.Add(16 * time.Hour), End: day.Add(16*time.Hour + time.Minute), Type: "talk"},
		Talk: true, Rel: "one_talk_20261130160000.ts", Kind: "talk"}
	w = httptest.NewRecorder()
	s.render(w, httptest.NewRequest("GET", "/cameras/one/recordings", nil), "recordings.html",
		recPage{Title: "one", Cam: "one", Days: []time.Time{day}, Day: day, Clips: []recClip{clip}, Kinds: []string{"talk"}})
	if b := w.Body.String(); !strings.Contains(b, `data-talk="one_talk_20261130160000.ts"`) {
		t.Error("the talk clip has no data-talk")
	}
}
