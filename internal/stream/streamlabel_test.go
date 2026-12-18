package stream

import "testing"

func TestStreamLabelNamesTheStream(t *testing.T) {
	for _, c := range []struct{ stream, want string }{
		{"", "back_yard"},
		{"main", "back_yard"},
		{"sub", "back_yard/sub"},
		{"zoom_sub", "back_yard/zoom_sub"},
	} {
		if got := streamLabel(Config{Name: "back_yard", Stream: c.stream}); got != c.want {
			t.Errorf("streamLabel(%q) = %q, want %q", c.stream, got, c.want)
		}
	}
}
