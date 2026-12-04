package control

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/VoltTech21/reostream/internal/config"
)

// releases.txt is one line per release, newest first: the version, a tab,
// and what a user would notice. A new release adds its line here before
// it is tagged. Built in, so the note costs no call to the internet.
//
//go:embed releases.txt
var releasesTxt string

// whatsNewMax is how many releases the note lists before it points at
// GitHub for the rest: someone coming from 0.2.3 gets a link, not a wall.
const whatsNewMax = 8

type noteRelease struct{ Version, Text string }

type whatsNew struct {
	Since    string
	Releases []noteRelease
	More     int
}

func parseReleases(s string) []noteRelease {
	var out []noteRelease
	for _, line := range strings.Split(s, "\n") {
		v, text, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && verKey(v) != nil {
			out = append(out, noteRelease{v, strings.TrimSpace(text)})
		}
	}
	return out
}

// verKey is a version's numbers, or nil for a build that is not a release
// ("dev", a bare revision).
func verKey(v string) []int {
	v = strings.TrimPrefix(v, "v")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return nil
	}
	out := make([]int, 3)
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out[i] = n
	}
	return out
}

func verLess(a, b []int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

func whatsNewPath(configPath string) string {
	return filepath.Join(filepath.Dir(configPath), "whatsnew.json")
}

type whatsNewState struct {
	Seen string `json:"seen"`
}

func writeSeen(configPath, v string) {
	b, _ := json.Marshal(whatsNewState{Seen: strings.TrimPrefix(v, "v")})
	_ = os.WriteFile(whatsNewPath(configPath), append(b, '\n'), 0o600)
}

// startWhatsNew runs once at start. With no record of a version seen, a
// fresh install starts at this one and is shown nothing. An install that
// already has cameras was running a version from before the note existed,
// so it starts at the release before this one and sees what this one adds.
func startWhatsNew(configPath, current string) {
	if configPath == "" || verKey(current) == nil {
		return
	}
	if _, err := os.Stat(whatsNewPath(configPath)); err == nil {
		return
	}
	seen := current
	if cfg, err := config.LoadRaw(configPath); err == nil && len(cfg.Cameras) > 0 {
		cur := verKey(current)
		for _, r := range parseReleases(releasesTxt) {
			if verLess(verKey(r.Version), cur) {
				seen = r.Version
				break
			}
		}
	}
	writeSeen(configPath, seen)
}

// whatsNewFor is the note to show: every release after the one last seen,
// up to this build, newest first. nil once dismissed, on a build that is
// not a release, or when nothing was ever recorded.
func whatsNewFor(configPath, current string) *whatsNew {
	cur := verKey(current)
	if configPath == "" || cur == nil {
		return nil
	}
	b, err := os.ReadFile(whatsNewPath(configPath))
	if err != nil {
		return nil
	}
	var st whatsNewState
	if json.Unmarshal(b, &st) != nil || verKey(st.Seen) == nil {
		return nil
	}
	seen := verKey(st.Seen)
	if !verLess(seen, cur) {
		return nil
	}
	w := &whatsNew{Since: st.Seen}
	for _, r := range parseReleases(releasesTxt) {
		k := verKey(r.Version)
		if verLess(seen, k) && !verLess(cur, k) {
			if len(w.Releases) < whatsNewMax {
				w.Releases = append(w.Releases, r)
			} else {
				w.More++
			}
		}
	}
	if len(w.Releases) == 0 {
		return nil
	}
	return w
}

func (s *Server) serveWhatsNewDismiss(w http.ResponseWriter, r *http.Request) {
	if v := buildVersion(); verKey(v) != nil {
		writeSeen(s.opts.ConfigPath, v)
	}
	// Back to the page the note was dismissed on. The Referer's path
	// already carries any ingress prefix; only one from this host is
	// followed.
	back := "/"
	if u, err := url.Parse(r.Referer()); err == nil && strings.EqualFold(u.Host, r.Host) && strings.HasPrefix(u.Path, "/") {
		back = u.Path
		if u.RawQuery != "" {
			back += "?" + u.RawQuery
		}
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}
