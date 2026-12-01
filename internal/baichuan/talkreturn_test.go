package baichuan

import (
	"encoding/binary"
	"testing"
)

// talkReturnPayload builds a payload laid out as the FE-P sends it.
func talkReturnPayload(micros uint32, mic, ref func(i int) int16) []byte {
	p := make([]byte, talkReturnLen)
	copy(p, "01dcH264")
	binary.LittleEndian.PutUint32(p[8:], 4096)
	binary.LittleEndian.PutUint32(p[12:], 40)
	binary.LittleEndian.PutUint32(p[16:], micros)
	binary.LittleEndian.PutUint32(p[20:], 51)
	copy(p[24:], []byte{0xf9, 0x23, 0x00, 0x02, 0x04, 0x00})
	copy(p[30:], "NONE")
	for i := range TalkReturnSamples {
		binary.LittleEndian.PutUint16(p[64+2*i:], uint16(mic(i)))
		binary.LittleEndian.PutUint16(p[64+2*TalkReturnSamples+2*i:], uint16(ref(i)))
	}
	return p
}

func TestTalkReturnSplitsMicrophoneAndSpeaker(t *testing.T) {
	p := talkReturnPayload(1398351744, func(i int) int16 { return int16(i) }, func(i int) int16 { return -int16(i) })
	r, ok := ParseTalkReturn(p)
	if !ok || r.Micros != 1398351744 || r.Mic[5] != 5 || r.Ref[5] != -5 || r.Mic[1023] != 1023 {
		t.Fatalf("%v %d %d %d", ok, r.Micros, r.Mic[5], r.Ref[5])
	}
	// A real P frame, or a payload of another size, is not a talk return.
	q := append([]byte(nil), p...)
	copy(q[30:], "H265")
	if _, ok := ParseTalkReturn(q); ok {
		t.Fatal("took a payload without NONE")
	}
	if _, ok := ParseTalkReturn(p[:4000]); ok {
		t.Fatal("took a short payload")
	}
}
