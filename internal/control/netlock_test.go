package control

import (
	"testing"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

func TestWebLockKeepsLastWebService(t *testing.T) {
	cases := []struct {
		name            string
		http, https     bool
		wantHTTP, wantS bool
	}{
		{"both on", true, true, false, false},
		{"http only", true, false, true, false},
		{"https only", false, true, false, true},
		{"both off", false, false, false, false},
	}
	for _, c := range cases {
		var np baichuan.NetPort
		np.HTTP.Enabled, np.HTTPS.Enabled = c.http, c.https
		svcs := netServices(np)
		gotHTTP := svcs[indexOf("http")].Locked != ""
		gotS := svcs[indexOf("https")].Locked != ""
		if gotHTTP != c.wantHTTP || gotS != c.wantS {
			t.Errorf("%s: locked http=%v https=%v, want %v %v", c.name, gotHTTP, gotS, c.wantHTTP, c.wantS)
		}
		for _, k := range []string{"rtsp", "onvif", "rtmp"} {
			if svcs[indexOf(k)].Locked != "" {
				t.Errorf("%s: %s locked", c.name, k)
			}
		}
	}
}
