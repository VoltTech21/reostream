package control

import (
	"context"
	"fmt"
	"net/http/httptest"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
)

func TestApplyModeSetsOnlyItsCamerasAndSwitches(t *testing.T) {
	cams := []Camera{{Name: "door"}, {Name: "yard"}, {Name: "garage"}}
	var mu sync.Mutex
	var got []string
	set := func(_ context.Context, c Camera, key string, on bool) error {
		mu.Lock()
		got = append(got, fmt.Sprintf("%s %s %v", c.Name, key, on))
		mu.Unlock()
		switch {
		case c.Name == "garage" && key == "siren":
			return errNoSwitch
		case c.Name == "yard" && key == "push":
			return fmt.Errorf("refused")
		}
		return nil
	}
	m := mode{Name: "Night", Cameras: []string{"yard", "garage"}, Set: map[string]bool{"siren": true, "push": false}}
	problems := applyMode(context.Background(), m, cams, set)
	sort.Strings(got)
	if strings.Join(got, "|") != "garage push false|garage siren true|yard push false|yard siren true" {
		t.Fatalf("set %v", got)
	}
	if len(problems) != 1 || !strings.HasPrefix(problems[0], "yard (push: refused") {
		t.Fatalf("problems %v (a camera without a switch is not one)", problems)
	}
	got = nil
	applyMode(context.Background(), mode{Name: "Away", Set: map[string]bool{"record": true}}, cams, set)
	if len(got) != 3 {
		t.Fatalf("every camera: %v", got)
	}
}

// Save, apply and delete through the page. The camera does not answer,
// so applying says what was not set rather than claiming it all.
func TestModesPage(t *testing.T) {
	s := newTestServer(t, Options{AllowNoPassword: true, ConfigPath: writeTestConfig(t, "cam1", "cam2")})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	c := flashBrowser(t)
	f := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/modes/save", url.Values{"name": {"Away"}, "all": {"1"}, "sw.push": {"on"}, "sw.siren": {"on"}, "sw.email": {""}}))
	if f.Outcome != "confirmed" {
		t.Fatalf("save: %+v", f)
	}
	mf := s.loadModes()
	if len(mf.Modes) != 1 || mf.Modes[0].Name != "Away" || len(mf.Modes[0].Set) != 2 || len(mf.Modes[0].Cameras) != 0 {
		t.Fatalf("saved %+v", mf)
	}
	if f := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/modes/save", url.Values{"name": {"Home"}, "sw.push": {"off"}})); f.Outcome != "refused" {
		t.Fatalf("no cameras ticked: %+v", f)
	}
	if f := takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/modes/save", url.Values{"name": {"Home"}, "all": {"1"}})); f.Outcome != "refused" {
		t.Fatalf("no switch set: %+v", f)
	}
	f = takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/modes/apply", url.Values{"name": {"Away"}}))
	if f.Outcome != "accepted" || !strings.Contains(f.Message, "cam1") || !strings.Contains(f.Message, "cam2") {
		t.Fatalf("apply: %+v", f)
	}
	if s.loadModes().Current != "Away" {
		t.Fatal("not current")
	}
	resp, err := c.Get(ts.URL + "/modes")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("page %d", resp.StatusCode)
	}
	if m, ok := haModeConfig("reostream", "test", s.loadModes()); !ok || !strings.Contains(string(m.Payload), `"options":["Away"]`) {
		t.Fatalf("select %s", m.Payload)
	}
	takenFlash(t, s, postForm(t, flashBrowser(t), ts.URL+"/modes/delete", url.Values{"name": {"Away"}}))
	if mf := s.loadModes(); len(mf.Modes) != 0 || mf.Current != "" {
		t.Fatalf("after delete %+v", mf)
	}
}
