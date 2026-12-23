package control

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// Turning the siren on detection off asked "The siren sounds out loud on
// every detection while this is on" (12-22): the warning is for turning it
// on. Each one-way warning names the value it is about.
func TestOneWayWarningsAskOnlyInTheirDirection(t *testing.T) {
	want := map[string]string{"Siren on detection": "1", "Remote access": "0"}
	for _, g := range groups() {
		if v, ok := want[g.Title]; ok {
			if g.ConfirmOnly != v || g.ConfirmReason == "" {
				t.Errorf("%s: ConfirmOnly %q, want %q", g.Title, g.ConfirmOnly, v)
			}
			delete(want, g.Title)
		}
	}
	if len(want) > 0 {
		t.Fatalf("groups not found: %v", want)
	}

	// The page's onsubmit, run with each value: the form submits without
	// asking for the safe one and asks for the risky one.
	src, err := os.ReadFile("templates/camera.html")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`onsubmit="return \{\{if \$group\.ConfirmOnly\}\}(.*?)\{\{end\}\}confirm`).FindSubmatch(src)
	if m == nil {
		t.Fatal("camera.html's settings form does not check ConfirmOnly")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node")
	}
	expr := strings.ReplaceAll(string(m[1]), "{{$group.ConfirmOnly}}", "1") + "confirm('x')"
	for value, wantAsked := range map[string]bool{"0": false, "1": true} {
		js := `var asked=false; function confirm(){asked=true;return true}
var form={elements:{value:{value:'` + value + `'}}};
(function(){ return ` + strings.ReplaceAll(expr, "this.", "form.") + ` })();
console.log(asked)`
		out, err := exec.Command("node", "-e", js).CombinedOutput()
		if err != nil {
			t.Fatalf("node: %v %s", err, out)
		}
		if got := strings.TrimSpace(string(out)) == "true"; got != wantAsked {
			t.Errorf("writing %s with ConfirmOnly 1: asked %v, want %v", value, got, wantAsked)
		}
	}
}
