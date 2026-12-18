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

// Shaped like pano's GetIsp with action 1 (2026-12-08), trimmed.
const ispReplyFmt = `[{"cmd":"GetIsp","code":0,"initial":{"Isp":{"backLight":"Off","channel":0,"dayNightThreshold":50,"exposure":"Auto","gain":{"max":62,"min":1},"nr3d":1,"rotation":0}},
"range":{"Isp":{"backLight":["Off","BackLightControl","DynamicRangeControl"],"channel":0,"dayNightThreshold":{"max":100,"min":0},"exposure":["Auto","LowNoise","Anti-Smearing","Manual"],"gain":{"max":100,"min":1},"nr3d":"boolean","rotation":"boolean"}},
"value":{"Isp":%s}}]`

type fakeISP struct {
	mu   sync.Mutex
	doc  map[string]any
	sets []map[string]any
}

func (f *fakeISP) serve(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch cmd := r.URL.Query().Get("cmd"); cmd {
		case "Login":
			w.Write([]byte(loginReply("tok")))
		case "Logout":
			w.Write([]byte(`[{"cmd":"Logout","code":0,"value":{"rspCode":200}}]`))
		case "GetIsp":
			b, _ := json.Marshal(f.doc)
			w.Write([]byte(strings.Replace(ispReplyFmt, "%s", string(b), 1)))
		case "SetIsp":
			body, _ := io.ReadAll(r.Body)
			var req []struct {
				Param struct {
					Isp map[string]any `json:"Isp"`
				} `json:"param"`
			}
			json.Unmarshal(body, &req)
			f.sets = append(f.sets, req[0].Param.Isp)
			f.doc = req[0].Param.Isp
			w.Write([]byte(`[{"cmd":"SetIsp","code":0,"value":{"rspCode":200}}]`))
		default:
			t.Errorf("unexpected cmd %q", cmd)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newISPServer(t *testing.T) (*Server, *httptest.Server, *fakeISP) {
	f := &fakeISP{doc: map[string]any{"backLight": "Off", "channel": 0, "dayNightThreshold": 50, "exposure": "Auto",
		"gain": map[string]any{"max": 62, "min": 1}, "nr3d": 1, "rotation": 0}}
	cam := f.serve(t)
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1"),
		CGIDial: func(Camera) (*cgi.Client, error) {
			return cgi.Dial(strings.TrimPrefix(cam.URL, "http://"), "admin", "")
		}})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts, f
}

func TestISPControlsComeFromTheCamerasRange(t *testing.T) {
	var value, initial, rng map[string]any
	var raw []struct{ Value, Initial, Range json.RawMessage }
	json.Unmarshal([]byte(strings.Replace(ispReplyFmt, "%s", `{"backLight":"Off","dayNightThreshold":40,"exposure":"LowNoise","gain":{"max":62,"min":1},"nr3d":0}`, 1)), &raw)
	for dst, src := range map[*map[string]any]json.RawMessage{&value: raw[0].Value, &initial: raw[0].Initial, &rng: raw[0].Range} {
		var d struct{ Isp map[string]any }
		json.Unmarshal(src, &d)
		*dst = d.Isp
	}
	got := map[string]ispControl{}
	for _, sp := range ispSpecs {
		if c, ok := ispControlFor(sp, value, initial, rng); ok {
			got[c.Key] = c
		}
	}
	if c := got["exposure"]; c.Kind != "choice" || len(c.Choices) != 4 || c.Value != "LowNoise" || c.Initial != "Auto" {
		t.Errorf("exposure %+v", c)
	}
	if c := got["dayNightThreshold"]; c.Kind != "number" || c.Min != 0 || c.Max != 100 || c.Value != "40" {
		t.Errorf("threshold %+v", c)
	}
	if c := got["gain.max"]; c.Kind != "number" || c.Max != 100 || c.Value != "62" {
		t.Errorf("gain.max %+v", c)
	}
	if c := got["nr3d"]; c.Kind != "toggle" || c.Value != "0" {
		t.Errorf("nr3d %+v", c)
	}
	// No range from this camera, no control: it does not have it.
	if _, ok := got["whiteBalance"]; ok {
		t.Error("a control with no range was offered")
	}
}

func TestISPWritesOneValueOfTheCamerasOwnDocument(t *testing.T) {
	s, ts, f := newISPServer(t)
	banner := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/cam1/isp", url.Values{"key": {"exposure"}, "value": {"Anti-Smearing"}}))
	if banner.Outcome != "confirmed" {
		t.Fatalf("banner %+v", banner)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) != 1 {
		t.Fatalf("%d writes", len(f.sets))
	}
	w := f.sets[0]
	if w["exposure"] != "Anti-Smearing" || w["backLight"] != "Off" || w["dayNightThreshold"] != float64(50) || w["rotation"] != float64(0) {
		t.Fatalf("written %v: other values changed or missing", w)
	}
}

func TestISPRefusesWhatTheCameraWouldNot(t *testing.T) {
	s, ts, f := newISPServer(t)
	for _, c := range []url.Values{
		{"key": {"exposure"}, "value": {"Sunny"}},
		{"key": {"dayNightThreshold"}, "value": {"101"}},
		{"key": {"gain.min"}, "value": {"80"}}, // above the most, 62
		{"key": {"nr3d"}, "value": {"yes"}},
	} {
		if b := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/cameras/cam1/isp", c)); b.Outcome != "refused" {
			t.Errorf("%v: %+v", c, b)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) != 0 {
		t.Fatalf("refused values were written: %v", f.sets)
	}
}

// Reading the page must never write: the rule for every control here.
func TestISPPageReadsOnly(t *testing.T) {
	_, _, f := newISPServer(t)
	c, err := cgi.Dial(strings.TrimPrefix(f.serve(t).URL, "http://"), "admin", "")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if p := readISPPage(t.Context(), c, 0); !p.Have || len(p.Controls) == 0 {
		t.Fatalf("page %+v", p)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sets) != 0 {
		t.Fatal("reading the page wrote to the camera")
	}
}
