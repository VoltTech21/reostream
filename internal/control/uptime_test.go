package control

import (
	"path/filepath"
	"testing"
	"time"
)

func TestUptimeBookCountsOnlyKnownMinutes(t *testing.T) {
	b := newUptimeBook("")
	const m = 1_000_000
	for i := int64(0); i < 90; i++ {
		b.note("door", m+i, minUp)
	}
	for i := int64(90); i < 100; i++ {
		b.note("door", m+i, minDown)
	}
	// reostream was off for an hour: unknown, not down.
	b.note("door", m+160, minUp)
	w := b.window("door", m+160, 24*60)
	p, ok := pct(w)
	if !ok {
		t.Fatal("no known minutes")
	}
	want := 100 * 91.0 / 101.0
	if p < want-0.01 || p > want+0.01 {
		t.Errorf("pct = %.3f, want %.3f", p, want)
	}
	if got := w[len(w)-2]; got != minUnknown {
		t.Errorf("gap minute = %d, want unknown", got)
	}
	// A minute noted twice keeps its worst state.
	b.note("door", m+160, minDown)
	if w := b.window("door", m+160, 1); w[0] != minDown {
		t.Errorf("same minute down = %d", w[0])
	}
}

func TestUptimeBookKeepsAWeekAndSurvivesASave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "uptime.json")
	b := newUptimeBook(path)
	start := int64(5_000_000)
	for i := int64(0); i < uptimeMinutes+50; i++ {
		b.note("yard", start+i, minUp)
	}
	if n := len(b.cams["yard"].M); n != uptimeMinutes {
		t.Fatalf("kept %d minutes, want %d", n, uptimeMinutes)
	}
	b.save()
	back := newUptimeBook(path)
	last := start + uptimeMinutes + 49
	if w := back.window("yard", last, 10); w[9] != minUp || w[0] != minUp {
		t.Errorf("after reload: %v", w)
	}
}

func TestUptimeViewBars(t *testing.T) {
	s := &Server{uptime: newUptimeBook("")}
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	m := unixMinute(now)
	for i := int64(0); i < 24*60; i++ {
		v := byte(minUp)
		if i >= 24*60-30 && i < 24*60-10 {
			v = minDown
		}
		s.uptime.note("door", m-24*60+1+i, v)
	}
	v := s.uptimeFor("door", now)
	if !v.Have || len(v.Bars) != 48 || v.Pct24 != "98.6%" {
		t.Fatalf("view: have=%v bars=%d pct=%s", v.Have, len(v.Bars), v.Pct24)
	}
	if c := v.Bars[47].Class; c != "part" {
		t.Errorf("last bar = %q, want part", c)
	}
	if c := v.Bars[0].Class; c != "up" {
		t.Errorf("first bar = %q, want up", c)
	}
}
