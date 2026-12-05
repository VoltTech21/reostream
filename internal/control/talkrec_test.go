package control

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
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

// #55: a recording still being written (the tail runs talkTail past the
// last word) is not listed: opened then, it played as however much had been
// saved, then showed its full length after a refresh, and seeking back in
// it went silent. It appears once it is finished.
func TestATalkStillRecordingIsNotListed(t *testing.T) {
	shortTalkTail(t)
	sub := hub.New(64)
	sub.SetHeader([]byte("HDR|"))
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path,
		Hubs: server.StaticHubs(map[string]*hub.Hub{"one/sub": sub})})

	rec := s.startTalkRecording(Camera{Name: "one"})
	sub.PublishKey([]byte("a|"), true)
	time.Sleep(talkTail / 3)
	if rec.Over() {
		t.Fatal("the recording ended before its tail")
	}
	if clips := talkClips(path, "one"); len(clips) != 0 {
		t.Fatalf("a recording in progress is listed: %v", clips)
	}
	<-rec.done
	clips := talkClips(path, "one")
	if len(clips) != 1 {
		t.Fatalf("got %d talk clips after it finished, want 1", len(clips))
	}
	waitForFile(t, filepath.Join(talkDir(path, "one"), clips[0].Rel), []byte("HDR|a|"))
}

// The camera page's indicator (talk.js) reads the recording in progress:
// how long it has run and how long until it is saved, and its Stop saves it
// at once instead of after the tail. The Recordings page says one is being
// saved until it is listed.
func TestTalkRecordingStateAndStop(t *testing.T) {
	old := talkTail
	talkTail = time.Minute // longer than the test: only Stop ends it
	t.Cleanup(func() { talkTail = old })
	sub := hub.New(64)
	sub.SetHeader([]byte("HDR|"))
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path,
		Hubs: server.StaticHubs(map[string]*hub.Hub{"one/sub": sub})})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	type state struct {
		On            bool
		Seconds, Left float64
		Tail          float64
	}
	get := func() state {
		resp, err := ts.Client().Get(ts.URL + "/cameras/one/talk/recording")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var st state
		if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
			t.Fatal(err)
		}
		return st
	}
	if st := get(); st.On {
		t.Fatalf("recording before any talk: %+v", st)
	}

	rec := s.startTalkRecording(Camera{Name: "one"})
	sub.PublishKey([]byte("a|"), true)
	rec.Heard()
	st := get()
	if !st.On || st.Tail != 60 || st.Left < 55 || st.Left > 60 {
		t.Fatalf("while talking: %+v", st)
	}
	resp, err := ts.Client().Get(ts.URL + "/cameras/one/recordings")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "Talk recording since") {
		t.Error("the Recordings page does not say a talk recording is being saved")
	}

	resp, err = ts.Client().Post(ts.URL+"/cameras/one/talk/recording/stop", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 {
		t.Fatalf("stop answered %d", resp.StatusCode)
	}
	if !rec.Over() {
		t.Fatal("Stop did not end the recording")
	}
	if st := get(); st.On {
		t.Fatalf("still recording after Stop: %+v", st)
	}
	if clips := talkClips(path, "one"); len(clips) != 1 {
		t.Fatalf("got %d talk clips after Stop, want 1", len(clips))
	}
}

// A recording cut off by a restart is left as .part; it is listed the next
// time Recordings is opened instead of hidden for good.
func TestAnUnfinishedTalkRecordingIsRecovered(t *testing.T) {
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	dir := talkDir(path, "one")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "one_talk_20261130163100.ts.part"), []byte("TS"), 0o644)
	if clips := talkClips(path, "one"); len(clips) != 0 {
		t.Fatalf("a .part file is listed before recovery: %v", clips)
	}
	s.recoverTalkParts("one")
	clips := talkClips(path, "one")
	if len(clips) != 1 || clips[0].Rel != "one_talk_20261130163100.ts" {
		t.Fatalf("after recovery: %v", clips)
	}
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

// A talk recording can be deleted from the Recordings page, one or all of
// a camera's, and nothing outside its folder (#55).
func TestTalkRecordingsCanBeDeleted(t *testing.T) {
	path := writeTestConfig(t, "one", "two")
	dir := talkDir(path, "one")
	os.MkdirAll(dir, 0o755)
	for _, f := range []string{"one_talk_20261130163100.ts", "one_talk_20261130163200.ts", "one_talk_20261130163300.ts"} {
		os.WriteFile(filepath.Join(dir, f), []byte("TS"), 0o644)
	}
	other := talkDir(path, "two")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "two_talk_20261130163100.ts"), []byte("TS"), 0o644)
	secret := filepath.Join(filepath.Dir(path), "secret_talk_20261130163100.ts")
	os.WriteFile(secret, []byte("NO"), 0o644)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	del := func(cam string, form url.Values) int {
		resp, err := ts.Client().PostForm(ts.URL+"/cameras/"+cam+"/recordings/talk/delete", form)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := del("one", url.Values{"f": {"one_talk_20261130163100.ts"}}); code != 200 {
		t.Fatalf("delete one: %d", code)
	}
	if n := len(talkClips(path, "one")); n != 2 {
		t.Fatalf("%d left after deleting one, want 2", n)
	}
	for _, f := range []string{"../secret_talk_20261130163100.ts", "../../secret_talk_20261130163100.ts", "../two/two_talk_20261130163100.ts"} {
		if code := del("one", url.Values{"f": {f}}); code != 404 {
			t.Errorf("%s answered %d, want 404", f, code)
		}
	}
	if code := del("one", url.Values{"all": {"1"}}); code != 200 {
		t.Fatalf("delete all: %d", code)
	}
	if n := len(talkClips(path, "one")); n != 0 {
		t.Fatalf("%d left after deleting all", n)
	}
	if len(talkClips(path, "two")) != 1 {
		t.Fatal("deleting one camera's recordings touched another's")
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatal("a file outside the talk folder was deleted")
	}
}

// A problem the page's Talk button hits in the browser lands in the log
// under the camera (#55), cut short, and a page cannot flood the log.
func TestTalkPageReportsGoToTheLog(t *testing.T) {
	path := writeTestConfig(t, "one")
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: path})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	talkReports.Lock()
	talkReports.at = nil
	talkReports.Unlock()

	post := func(m string) int {
		resp, err := ts.Client().PostForm(ts.URL+"/cameras/one/talk/report", url.Values{"m": {m}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := post("microphone refused: NotAllowedError"); code != 204 {
		t.Fatalf("report answered %d", code)
	}
	if !strings.Contains(logged.String(), `control: one: talk: the page says "microphone refused: NotAllowedError"`) {
		t.Fatalf("log: %s", logged.String())
	}
	post(strings.Repeat("x", 1000))
	if strings.Contains(logged.String(), strings.Repeat("x", 301)) {
		t.Fatal("a long report went into the log whole")
	}
	limited := false
	for i := 0; i < 30; i++ {
		if post("again") == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("30 reports in a row were all logged")
	}
}
