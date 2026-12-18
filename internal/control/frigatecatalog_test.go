package control

import (
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

func postedRule(t *testing.T, v url.Values) (ruleForm, error) {
	t.Helper()
	r := httptest.NewRequest("POST", "/", strings.NewReader(v.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if err := r.ParseForm(); err != nil {
		t.Fatal(err)
	}
	return parseRuleForm(r)
}

func TestParseRuleForm(t *testing.T) {
	f, err := postedRule(t, url.Values{"frigate_camera": {"yard"}, "picker": {"1"},
		"labels.yard": {"car", "motion"}, "labels.lounge": {"dog"}, "zones.lounge": {"couch"},
		"when": {"between"}, "from": {"17:30"}, "to": {"06:45"}})
	if err != nil || f.Hours != "17:30-06:45" || !slices.Equal(f.Labels, []string{"car", "motion"}) || f.Zones != nil {
		t.Fatalf("%+v %v", f, err)
	}
	// Person alone is the default, written as nothing; any time is empty.
	f, err = postedRule(t, url.Values{"frigate_camera": {"lounge"}, "picker": {"1"}, "labels.lounge": {"person"}, "when": {"any"}})
	if err != nil || f.Labels != nil || f.Hours != "" {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range []url.Values{
		{"when": {"dark"}},
		{"frigate_camera": {"x"}, "when": {"between"}, "from": {"17:00"}},
		{"frigate_camera": {"x"}, "when": {"between"}, "from": {"25:00"}, "to": {"06:00"}},
		{"frigate_camera": {"x"}, "when": {"sometimes"}},
	} {
		if _, err := postedRule(t, bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
}

func TestNewRuleView(t *testing.T) {
	cams := map[string]*frigateCam{
		"yard":   {labels: []string{"car", "person"}, zones: []string{"driveway", "porch"}},
		"lounge": {labels: []string{"person"}},
	}
	v := newRuleView(cams, "yard", []string{"car"}, []string{"porch"}, "17:00-07:00", true)
	if v.When != "between" || v.From != "17:00" || v.To != "07:00" || len(v.Cameras) != 2 {
		t.Fatalf("%+v", v)
	}
	lounge, pano := v.Cameras[0], v.Cameras[1]
	if lounge.Selected || !pano.Selected {
		t.Fatalf("selection %+v", v.Cameras)
	}
	var ticked []string
	for _, c := range append(pano.Labels, pano.Zones...) {
		if c.Checked {
			ticked = append(ticked, c.Value)
		}
	}
	if !slices.Equal(ticked, []string{"car", "porch"}) {
		t.Fatalf("pano ticked %v", ticked)
	}
	// Another camera starts at person, anywhere; motion is offered last.
	if last := lounge.Labels[len(lounge.Labels)-1]; last.Value != lightMotion || !lounge.Labels[0].Checked {
		t.Fatalf("lounge %+v", lounge.Labels)
	}
	if v := newRuleView(cams, "", nil, nil, "dark", false); v.When != "dark" || v.Cameras[0].Selected || v.Cameras[1].Selected {
		t.Fatalf("no camera chosen: %+v", v)
	}
	if defaultFrigateCamera(cams, "pano") != "" || defaultFrigateCamera(cams, "lounge") != "lounge" || defaultFrigateCamera(nil, "pano") != "pano" {
		t.Fatal("default camera")
	}
}

// The shared rule rows render on the Audio page: a camera choice, that
// camera's own checkboxes, and the when buttons.
func TestRuleRowsRender(t *testing.T) {
	cams := map[string]*frigateCam{"yard": {labels: []string{"car", "person"}, zones: []string{"porch"}}, "lounge": {}}
	sc := soundControlView{Frigate: true, Rule: newRuleView(cams, "yard", []string{"car"}, nil, "18:00-06:00", false)}
	sc.Rule.For = "Plays for"
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "one")})
	w := httptest.NewRecorder()
	s.render(w, httptest.NewRequest("GET", "/cameras/one/settings/audio", nil), "camera.html",
		cameraPage{Title: "one", Camera: Camera{Name: "one"}, Cat: "audio", SoundControl: sc, HasSoundControl: true})
	body := w.Body.String()
	for _, want := range []string{
		`<option value="yard" selected>yard</option>`,
		`name="labels.yard" value="car" checked`,
		`name="zones.yard" value="porch">`,
		`<div class="rule-for" data-cam="lounge" hidden>`,
		`value="between" checked`,
		`name="from" value="18:00"`,
		`assets/frigaterule.js`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(body, `value="motion"`) {
		t.Error("sound offers any motion")
	}
}
