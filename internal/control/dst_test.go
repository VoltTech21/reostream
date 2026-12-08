package control

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/VoltTech21/reostream/internal/cgi"
)

// Shaped like pano's GetTime with action 1 (2026-12-08).
const dstRange = `{"Dst":{"enable":"boolean","endHour":{"max":23,"min":0},"endMin":{"max":59,"min":0},"endMon":{"max":12,"min":1},"endSec":{"max":59,"min":0},"endWeek":{"max":5,"min":1},"endWeekday":{"max":6,"min":0},"offset":{"max":2,"min":1},"startHour":{"max":23,"min":0},"startMin":{"max":59,"min":0},"startMon":{"max":12,"min":1},"startSec":{"max":59,"min":0},"startWeek":{"max":5,"min":1},"startWeekday":{"max":6,"min":0}}}`

func TestDSTWritesTheRuleAndNotTheClock(t *testing.T) {
	var mu sync.Mutex
	dst := map[string]any{"enable": 1, "endHour": 2, "endMin": 0, "endMon": 11, "endSec": 0, "endWeek": 1, "endWeekday": 0,
		"offset": 1, "startHour": 2, "startMin": 0, "startMon": 3, "startSec": 0, "startWeek": 2, "startWeekday": 0}
	var sets []map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch cmd := r.URL.Query().Get("cmd"); cmd {
		case "Login":
			w.Write([]byte(loginReply("tok")))
		case "Logout":
			w.Write([]byte(`[{"cmd":"Logout","code":0,"value":{"rspCode":200}}]`))
		case "GetTime":
			b, _ := json.Marshal(dst)
			w.Write([]byte(`[{"cmd":"GetTime","code":0,"range":` + dstRange + `,"value":{"Dst":` + string(b) + `,"Time":{"isDst":0,"hour":11}}}]`))
		case "SetTime":
			body, _ := io.ReadAll(r.Body)
			var req []struct{ Param map[string]json.RawMessage }
			json.Unmarshal(body, &req)
			sets = append(sets, req[0].Param)
			json.Unmarshal(req[0].Param["Dst"], &dst)
			w.Write([]byte(`[{"cmd":"SetTime","code":0,"value":{"rspCode":200}}]`))
		default:
			t.Errorf("unexpected cmd %q", cmd)
		}
	}))
	t.Cleanup(srv.Close)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"),
		CGIDial: func(Camera) (*cgi.Client, error) {
			return cgi.Dial(strings.TrimPrefix(srv.URL, "http://"), "admin", "")
		}})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)

	// Europe's rule: last Sunday of March to last Sunday of October.
	b := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/cam1/time/dst", url.Values{
		"enable": {"1"}, "offset": {"1"}, "startWeek": {"5"}, "startWeekday": {"0"}, "startMon": {"3"}, "startHour": {"1"},
		"endWeek": {"5"}, "endWeekday": {"0"}, "endMon": {"10"}, "endHour": {"1"}}))
	if b.Outcome != "confirmed" {
		t.Fatalf("banner %+v", b)
	}
	mu.Lock()
	if len(sets) != 1 || sets[0]["Time"] != nil {
		t.Fatalf("writes %v: the Time document must not be sent", sets)
	}
	if dst["startWeek"] != float64(5) || dst["endMon"] != float64(10) || dst["startSec"] != float64(0) {
		t.Fatalf("dst after %v", dst)
	}
	mu.Unlock()

	b = takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/cam1/time/dst", url.Values{"enable": {"1"}, "offset": {"3"}}))
	if b.Outcome != "refused" {
		t.Fatalf("an offset of 3 was taken: %+v", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sets) != 1 {
		t.Fatal("a refused rule was written")
	}
}
