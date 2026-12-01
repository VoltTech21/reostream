package baichuan

import (
	"bytes"
	"encoding/binary"
)

// TalkReturn is one block the camera sends back during a full duplex talk
// session in mixAudioStream mode: 64 ms of its microphone and of what its
// speaker played, side by side, for the client to cancel the echo with.
//
// Wire facts, an FE-P fisheye on 12-01, from a tone played through its
// speaker (docs/protocol.md, Talk): message 202 from the talk open on, every
// 64 ms, each payload 4160 bytes:
//
//	0   "01dc" "H264"     a P frame's media header, though nothing in it is video
//	8   uint32 4096       length of what follows the inner header
//	12  uint32 40         length of the inner header
//	16  uint32            microseconds, stepping 64,000 a block
//	20  uint32 51
//	24  inner header, 40 bytes: f9 23 00 02 04 00 "NONE" and a table
//	    of sections, 0x800 bytes each
//	64  1024 samples, 16 bit little-endian at 16 kHz: the microphone,
//	    with the speaker's sound in it
//	2112 1024 samples: what the speaker played (zero while it plays nothing)
//
// The Reolink app cancels the echo itself from these two (the camera does
// not), which is why talking through it does not bring the talker's own
// voice back.
type TalkReturn struct {
	Micros uint32
	Mic    []int16
	Ref    []int16
}

// TalkReturnSamples is the samples in each half of a TalkReturn.
const TalkReturnSamples = 1024

const talkReturnLen = 64 + 4*TalkReturnSamples

// ParseTalkReturn reads one talk return payload. ok is false for anything
// not laid out as above, which a caller treats as a camera whose return it
// cannot use.
func ParseTalkReturn(p []byte) (TalkReturn, bool) {
	if len(p) != talkReturnLen || !bytes.Equal(p[0:4], magicPFrame) || string(p[4:8]) != "H264" ||
		binary.LittleEndian.Uint32(p[8:]) != 4*TalkReturnSamples || binary.LittleEndian.Uint32(p[12:]) != 40 ||
		string(p[30:34]) != "NONE" {
		return TalkReturn{}, false
	}
	r := TalkReturn{
		Micros: binary.LittleEndian.Uint32(p[16:]),
		Mic:    make([]int16, TalkReturnSamples),
		Ref:    make([]int16, TalkReturnSamples),
	}
	for i := range TalkReturnSamples {
		r.Mic[i] = int16(binary.LittleEndian.Uint16(p[64+2*i:]))
		r.Ref[i] = int16(binary.LittleEndian.Uint16(p[64+2*TalkReturnSamples+2*i:]))
	}
	return r, true
}
