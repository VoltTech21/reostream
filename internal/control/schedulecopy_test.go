package control

import (
	"strings"
	"testing"
)

// A target with fewer kinds and a different channel keeps its own
// channel and enable; what it lacks is skipped, not added.
func TestCopySchedulesKeepsTheTargetsShape(t *testing.T) {
	src := strings.NewReplacer("111", "000", "101", "011", "<valueTable>010", "<valueTable>111").Replace(schedDoc)
	dst := strings.NewReplacer("<channelId>0", "<channelId>3",
		"<item>\n<type>crossline</type>\n<index>1</index>\n<valueTable>010</valueTable>\n</item>\n", "").Replace(schedDoc)
	out, copied, skipped := copySchedules([]byte(src), []byte(dst))
	if copied != 3 || skipped != 1 {
		t.Fatalf("copied %d skipped %d", copied, skipped)
	}
	got := parseSchedules(out)
	want := []string{"MD:000", "people:011", "crossline:000"}
	if len(got) != len(want) {
		t.Fatalf("items %+v", got)
	}
	for i, it := range got {
		if it.Type+":"+it.Table != want[i] {
			t.Errorf("item %d: %s:%s, want %s", i, it.Type, it.Table, want[i])
		}
	}
	if !strings.Contains(string(out), "<channelId>3</channelId>") {
		t.Fatal("the target's channel was not kept")
	}
	// A different week length (another firmware) is skipped, not forced.
	short := strings.ReplaceAll(schedDoc, "<valueTable>111", "<valueTable>11")
	if _, c, sk := copySchedules([]byte(src), []byte(short)); c != 3 || sk != 1 {
		t.Fatalf("length mismatch: copied %d skipped %d", c, sk)
	}
}
