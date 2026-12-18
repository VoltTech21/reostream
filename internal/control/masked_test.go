package control

import "testing"

func TestSameOrMasked(t *testing.T) {
	cases := []struct {
		sent, got string
		want      bool
	}{
		{"reotest2@example.invalid", "re****t2@example.invalid", true},
		{"reotest2@example.invalid", "reotest2@example.invalid", true},
		{"other@example.invalid", "re****t2@example.invalid", false},
		{"zz****yy@other.invalid", "re****t1@example.invalid", false},
		{"re****t2@example.invalid", "re****t2@example.invalid", true},
		{"ret2@example.invalid", "re****t2@example.invalid", false},
		{"reotest2b@example.invalid", "reo***t2b@example.invalid", true},
		{"reotest2c@example.invalid", "reo***t2b@example.invalid", false},
		{"", "", true},
		{"a", "b", false},
	}
	for _, c := range cases {
		if got := sameOrMasked(c.sent, c.got); got != c.want {
			t.Errorf("sameOrMasked(%q, %q) = %v, want %v", c.sent, c.got, got, c.want)
		}
	}
}
