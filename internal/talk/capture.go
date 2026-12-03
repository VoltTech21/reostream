package talk

import (
	"encoding/binary"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/VoltTech21/reostream/internal/baichuan"
)

// With REOSTREAM_TALK_CAPTURE set to a folder, each talk session saves its
// talk return there as a stereo 16 kHz WAV, the microphone left and the
// speaker right, for tuning internal/aec against real talk (talkprobe
// -cancel reads it). Off unless set; nothing a user sees.

type capture struct {
	path     string
	mic, ref []int16
}

func startCapture(camera string) *capture {
	dir := os.Getenv("REOSTREAM_TALK_CAPTURE")
	if dir == "" {
		return nil
	}
	name := fmt.Sprintf("%s_%s.wav", camera, time.Now().Format("20060102-150405"))
	return &capture{path: filepath.Join(dir, name)}
}

func (c *capture) add(r baichuan.TalkReturn) {
	if c == nil {
		return
	}
	c.mic = append(c.mic, r.Mic...)
	c.ref = append(c.ref, r.Ref...)
}

func (c *capture) close() {
	if c == nil || len(c.mic) == 0 {
		return
	}
	n := min(len(c.mic), len(c.ref))
	b := make([]byte, 44+4*n)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+4*n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 2)
	binary.LittleEndian.PutUint32(b[24:], 16000)
	binary.LittleEndian.PutUint32(b[28:], 16000*4)
	binary.LittleEndian.PutUint16(b[32:], 4)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(4*n))
	for i := range n {
		binary.LittleEndian.PutUint16(b[44+4*i:], uint16(c.mic[i]))
		binary.LittleEndian.PutUint16(b[46+4*i:], uint16(c.ref[i]))
	}
	if err := os.WriteFile(c.path, b, 0o644); err != nil {
		log.Printf("talk: capture: %v", err)
		return
	}
	log.Printf("talk: captured %.1f s to %s", float64(n)/16000, c.path)
}
