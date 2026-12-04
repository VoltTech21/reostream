package control

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func whatsNewConfig(t *testing.T, cameras bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	text := "[control]\nallow_no_password = true\n"
	if cameras {
		text += "\n[[camera]]\nname = \"porch\"\naddress = \"192.0.2.9\"\nstreams = [\"main\"]\n"
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A fresh install is shown nothing; an install that already had cameras
// before the note existed sees what this release adds.
func TestWhatsNewFirstRun(t *testing.T) {
	fresh := whatsNewConfig(t, false)
	startWhatsNew(fresh, "v0.2.21")
	if w := whatsNewFor(fresh, "v0.2.21"); w != nil {
		t.Fatalf("fresh install shown %+v", w)
	}

	upgraded := whatsNewConfig(t, true)
	startWhatsNew(upgraded, "v0.2.21")
	w := whatsNewFor(upgraded, "v0.2.21")
	if w == nil || w.Since != "0.2.20" || len(w.Releases) != 1 || w.Releases[0].Version != "0.2.21" {
		t.Fatalf("upgrade from before the note: %+v", w)
	}
}

// Skipping versions lists every release since the one last seen, newest
// first, capped with a count of the rest; dismissing hides it until the
// next update.
func TestWhatsNewAcrossSkippedVersions(t *testing.T) {
	path := whatsNewConfig(t, true)
	writeSeen(path, "v0.2.17")
	w := whatsNewFor(path, "v0.2.21")
	if w == nil || len(w.Releases) != 4 || w.Releases[0].Version != "0.2.21" || w.Releases[3].Version != "0.2.18" || w.More != 0 {
		t.Fatalf("0.2.17 to 0.2.21: %+v", w)
	}

	writeSeen(path, "0.2.3")
	w = whatsNewFor(path, "0.2.21")
	if w == nil || len(w.Releases) != whatsNewMax || w.More == 0 {
		t.Fatalf("from 0.2.3: %+v", w)
	}

	writeSeen(path, "0.2.21")
	if w := whatsNewFor(path, "0.2.21"); w != nil {
		t.Fatalf("dismissed, still shown %+v", w)
	}
	if w := whatsNewFor(path, "dev"); w != nil {
		t.Fatalf("dev build shown %+v", w)
	}
}

// Every line of releases.txt parses, newest first, so a mistyped line does
// not silently drop out of the note.
func TestReleasesFileIsNewestFirst(t *testing.T) {
	lines := 0
	for _, l := range strings.Split(releasesTxt, "\n") {
		if strings.TrimSpace(l) != "" {
			lines++
		}
	}
	rs := parseReleases(releasesTxt)
	if len(rs) != lines {
		t.Fatalf("%d lines, %d parsed", lines, len(rs))
	}
	for i := 1; i < len(rs); i++ {
		if !verLess(verKey(rs[i].Version), verKey(rs[i-1].Version)) {
			t.Fatalf("%s listed after %s", rs[i].Version, rs[i-1].Version)
		}
	}
}
