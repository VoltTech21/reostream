package alarms

import (
	"context"
	"log"
	"sort"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// channelRouter keeps the state of every configured camera behind one NVR
// or Home Hub, keyed by its channel there.
type channelRouter struct {
	cams map[int]string
	cur  map[int]State
}

func newChannelRouter(cams map[int]string) *channelRouter {
	return &channelRouter{cams: cams, cur: map[int]State{}}
}

// push applies one alarm push. Only the channels it names change: a
// recorder need not list every channel each time, and one it leaves out
// keeps what it had.
func (r *channelRouter) push(now time.Time, events []baichuan.AlarmEvent) []Change {
	by := map[int][]baichuan.AlarmEvent{}
	for _, e := range events {
		if _, ok := r.cams[e.Channel]; ok {
			by[e.Channel] = append(by[e.Channel], e)
		}
	}
	var out []Change
	for _, ch := range sortedChannels(by) {
		next := stateOf(by[ch])
		out = append(out, diff(r.cams[ch], now, r.cur[ch], next)...)
		r.cur[ch] = next
	}
	return out
}

// reset ends whatever was on, for when the connection is lost.
func (r *channelRouter) reset(now time.Time) []Change {
	var out []Change
	for _, ch := range sortedChannels(r.cur) {
		out = append(out, diff(r.cams[ch], now, r.cur[ch], State{})...)
	}
	r.cur = map[int]State{}
	return out
}

func sortedChannels[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for ch := range m {
		out = append(out, ch)
	}
	sort.Ints(out)
	return out
}

// WatchRecorder follows every camera behind one NVR or Home Hub over a
// single connection, since a recorder's alarm session already carries all
// of its channels and a recorder allows only a handful of connections.
// cams maps each channel to its camera's name. Like WatchLight, it
// reconnects with backoff and ends what was on when the connection drops.
func WatchRecorder(ctx context.Context, cams map[int]string, dial func(context.Context) (*baichuan.Conn, error), fn func(Change), light func(camera string, on bool)) {
	r := newChannelRouter(cams)
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		started := time.Now()
		err := listen(ctx, dial, func(_ *baichuan.Conn, events []baichuan.AlarmEvent) {
			for _, c := range r.push(time.Now(), events) {
				fn(c)
			}
		}, func(_ *baichuan.Conn, list []baichuan.FloodlightStatus) {
			if light == nil {
				return
			}
			for _, f := range list {
				if name, ok := cams[f.Channel]; ok {
					light(name, f.On())
				}
			}
		}, nil)
		for _, c := range r.reset(time.Now()) {
			fn(c)
		}
		if ctx.Err() != nil {
			return
		}
		if time.Since(started) > time.Minute {
			backoff = 2 * time.Second
		}
		log.Printf("alarms: recorder with %d cameras: %v; again in %s", len(cams), err, backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
}
