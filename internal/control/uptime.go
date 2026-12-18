package control

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Uptime: each camera's state noted once a minute, a week of minutes kept
// (10,080 bytes a camera), and shown on its Fleet card as the last day's
// percentage and a strip of 48 half hours. It reads the states the page
// already has in memory; no camera is asked anything for it.
//
// Up is streaming, asleep (a battery camera doing what it should) or in
// privacy mode (off on purpose); down is down, reconnecting or no video.
// A minute reostream itself was not running is unknown, not down, so a
// restart of reostream does not count against a camera.

const (
	uptimeMinutes = 7 * 24 * 60
	minUnknown    = 0
	minUp         = 1
	minDown       = 2
)

type uptimeBook struct {
	mu   sync.Mutex
	path string
	cams map[string]*uptimeTrack
}

type uptimeTrack struct {
	Last int64  `json:"last"` // the minute the last byte of M is for
	M    []byte `json:"m"`
}

type uptimeFile map[string]struct {
	Last int64  `json:"last"`
	M    string `json:"m"`
}

func newUptimeBook(path string) *uptimeBook {
	b := &uptimeBook{path: path, cams: map[string]*uptimeTrack{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return b
	}
	var f uptimeFile
	if json.Unmarshal(raw, &f) != nil {
		return b
	}
	for cam, t := range f {
		if m, err := base64.StdEncoding.DecodeString(t.M); err == nil {
			b.cams[cam] = &uptimeTrack{Last: t.Last, M: m}
		}
	}
	return b
}

// note records camera's state for minute m, with every minute since its
// last note unknown.
func (b *uptimeBook) note(camera string, m int64, v byte) {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.cams[camera]
	if t == nil {
		t = &uptimeTrack{Last: m - 1}
		b.cams[camera] = t
	}
	if m <= t.Last {
		if m == t.Last && len(t.M) > 0 && v == minDown {
			t.M[len(t.M)-1] = v // a minute's worst state wins
		}
		return
	}
	gap := m - t.Last - 1
	if gap > uptimeMinutes {
		gap = uptimeMinutes
		t.M = t.M[:0]
	}
	for i := int64(0); i < gap; i++ {
		t.M = append(t.M, minUnknown)
	}
	t.M = append(t.M, v)
	t.Last = m
	if over := len(t.M) - uptimeMinutes; over > 0 {
		t.M = append(t.M[:0], t.M[over:]...)
	}
}

// window is camera's last n minutes up to minute now, oldest first.
func (b *uptimeBook) window(camera string, now int64, n int) []byte {
	out := make([]byte, n)
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.cams[camera]
	if t == nil {
		return out
	}
	for i := 0; i < n; i++ {
		m := now - int64(n-1-i)
		idx := len(t.M) - 1 - int(t.Last-m)
		if idx >= 0 && idx < len(t.M) && m <= t.Last {
			out[i] = t.M[idx]
		}
	}
	return out
}

func (b *uptimeBook) save() {
	b.mu.Lock()
	f := uptimeFile{}
	for cam, t := range b.cams {
		f[cam] = struct {
			Last int64  `json:"last"`
			M    string `json:"m"`
		}{t.Last, base64.StdEncoding.EncodeToString(t.M)}
	}
	b.mu.Unlock()
	raw, err := json.Marshal(f)
	if err != nil || b.path == "" {
		return
	}
	tmp := b.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		log.Printf("control: uptime: %v", err)
		return
	}
	if err := os.Rename(tmp, b.path); err != nil {
		log.Printf("control: uptime: %v", err)
	}
}

func uptimeValue(state string) (byte, bool) {
	switch state {
	case "streaming", "asleep", "privacy":
		return minUp, true
	case "down", "reconnecting", "novideo":
		return minDown, true
	}
	return minUnknown, false
}

func unixMinute(t time.Time) int64 { return t.Unix() / 60 }

// uptimeSampler notes every camera's state each minute and saves the book
// every five.
func (s *Server) uptimeSampler() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	saves := 0
	for range tick.C {
		cams, err := s.fleet()
		if err != nil {
			continue
		}
		m := unixMinute(time.Now())
		for _, e := range railEntries(cams, s.opts.Status) {
			if v, ok := uptimeValue(e.State); ok {
				s.uptime.note(e.Name, m, v)
			}
		}
		if saves++; saves%5 == 0 {
			s.uptime.save()
		}
	}
}

// uptimeView is one camera's uptime as the Fleet card shows it.
type uptimeView struct {
	Have  bool
	Pct24 string
	Pct7  string
	Bars  []uptimeBar
	Title string
}

type uptimeBar struct {
	Class string // up, down, part, none
	Title string
}

func pct(w []byte) (float64, bool) {
	up, down := 0, 0
	for _, v := range w {
		switch v {
		case minUp:
			up++
		case minDown:
			down++
		}
	}
	if up+down == 0 {
		return 0, false
	}
	return 100 * float64(up) / float64(up+down), true
}

func pctText(p float64) string {
	if p >= 99.95 {
		return "100%"
	}
	return fmt.Sprintf("%.1f%%", p)
}

func (s *Server) uptimeFor(camera string, now time.Time) uptimeView {
	m := unixMinute(now)
	day := s.uptime.window(camera, m, 24*60)
	week := s.uptime.window(camera, m, uptimeMinutes)
	v := uptimeView{}
	p24, ok := pct(day)
	if !ok {
		return v
	}
	v.Have, v.Pct24 = true, pctText(p24)
	if p7, ok := pct(week); ok {
		v.Pct7 = pctText(p7)
	}
	v.Title = "Up " + v.Pct24 + " of the last 24 hours"
	if v.Pct7 != "" {
		v.Title += ", " + v.Pct7 + " of the last 7 days"
	}
	start := now.Add(-24 * time.Hour)
	for i := 0; i < 48; i++ {
		seg := day[i*30 : (i+1)*30]
		up, down := 0, 0
		for _, x := range seg {
			if x == minUp {
				up++
			} else if x == minDown {
				down++
			}
		}
		from := start.Add(time.Duration(i*30) * time.Minute).Local().Format("15:04")
		to := start.Add(time.Duration((i+1)*30) * time.Minute).Local().Format("15:04")
		b := uptimeBar{Class: "none", Title: from + " to " + to + ": no record"}
		switch {
		case down > 0 && up == 0:
			b = uptimeBar{Class: "down", Title: fmt.Sprintf("%s to %s: down %d min", from, to, down)}
		case down > 0:
			b = uptimeBar{Class: "part", Title: fmt.Sprintf("%s to %s: down %d min", from, to, down)}
		case up > 0:
			b = uptimeBar{Class: "up", Title: from + " to " + to + ": up"}
		}
		v.Bars = append(v.Bars, b)
	}
	return v
}

// serveUptime is every camera's uptime, for the Fleet page to redraw
// its badges and strips each minute without a reload.
func (s *Server) serveUptime(w http.ResponseWriter, r *http.Request) {
	cams, _ := s.fleet()
	out := map[string]uptimeView{}
	now := time.Now()
	for _, c := range cams {
		out[c.Name] = s.uptimeFor(c.Name, now)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(out)
}

// uptimePath is where the book is kept: beside the config.
func uptimePath(configPath string) string {
	if configPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(configPath), "uptime.json")
}
