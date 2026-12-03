package baichuan

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

const supportFixture = `<?xml version="1.0" encoding="UTF-8" ?>
<body>
<Support version="1.1">
<IOInputPortNum>0</IOInputPortNum>
<IOOutputPortNum>0</IOOutputPortNum>
<diskNum>0</diskNum>
<channelNum>1</channelNum>
<audioNum>1</audioNum>
<ptzMode>none</ptzMode>
<wifi>0</wifi>
<audioTalk>%s</audioTalk>
<audioAlarm>1</audioAlarm>
<noExternStream>%s</noExternStream>
</Support>
</body>`

func supportXML(talk, noExtern string) []byte {
	s := supportFixture
	// crude, but keeps the fixture readable as real camera output
	out := ""
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+1 < len(s) && s[i+1] == 's' {
			if n == 0 {
				out += talk
			} else {
				out += noExtern
			}
			n++
			i++
			continue
		}
		out += string(s[i])
	}
	return []byte(out)
}

// These two flags are the ones that were established the slow way against
// real cameras, so they are the ones worth pinning.
func TestSupportReportsTalkAndExternStream(t *testing.T) {
	tests := []struct {
		name           string
		talk, noExtern string
		wantTalk       bool
		wantExtern     bool
	}{
		{"fisheye: speaks, no balanced stream", "1", "1", true, false},
		{"pano: speaks, has balanced stream", "1", "0", true, true},
		{"the six others: no speaker", "0", "0", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := ParseSupport(supportXML(tt.talk, tt.noExtern))
			if err != nil {
				t.Fatal(err)
			}
			if s.CanTalk() != tt.wantTalk {
				t.Errorf("CanTalk = %v, want %v", s.CanTalk(), tt.wantTalk)
			}
			if s.HasExternStream() != tt.wantExtern {
				t.Errorf("HasExternStream = %v, want %v", s.HasExternStream(), tt.wantExtern)
			}
		})
	}
}

func TestSupportReportsNoPTZOnAFixedCamera(t *testing.T) {
	s, err := ParseSupport(supportXML("1", "0"))
	if err != nil {
		t.Fatal(err)
	}
	if s.HasPTZ() {
		t.Error("HasPTZ true for a camera reporting ptzMode none")
	}
}

// supportReply frames body as a camera's reply to the support read, with
// PayloadOff at off (0 for none), and reads it back through a Reader keyed
// with key.
func supportReply(t *testing.T, key, body []byte, off uint32) Message {
	t.Helper()
	h := Header{MsgID: MsgIDGetSupport, MsgLen: uint32(len(body)), EncByte: 200, Class: ClassModern24, PayloadOff: off}
	r := NewReader(bytes.NewReader(append(h.Encode(), body...)))
	r.SetAESKey(key)
	m, err := r.Next()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSupportReplyLayouts(t *testing.T) {
	key := AESKey(fixtureNonce, fixturePassword)
	doc := supportXML("1", "0")
	enc := func(b []byte) []byte {
		out, err := AESEncrypt(key, b)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	ext := []byte(`<?xml version="1.0" encoding="UTF-8" ?>` + "\n" + `<Extension version="1.1">` + "\n<channelId>0</channelId>\n</Extension>\n")

	for _, tc := range []struct {
		name string
		body []byte
		off  uint32
	}{
		{"document alone", enc(doc), 0},
		{"offset inside the document", enc(doc), 90},
		{"extension then a separately encrypted document", append(enc(ext), enc(doc)...), uint32(len(ext))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, err := parseSupportReply(supportReply(t, key, tc.body, tc.off))
			if err != nil {
				t.Fatal(err)
			}
			if !s.CanTalk() || s.Support.ChannelNum != 1 {
				t.Fatalf("parsed %+v", s.Support)
			}
		})
	}
}

func TestSupportReplyErrorDescribesTheReply(t *testing.T) {
	key := AESKey(fixtureNonce, fixturePassword)
	cut, err := AESEncrypt(key, supportXML("1", "0")[:90])
	if err != nil {
		t.Fatal(err)
	}
	_, err = parseSupportReply(supportReply(t, key, cut, 0))
	if err == nil {
		t.Fatal("a truncated document parsed")
	}
	for _, want := range []string{"status 200", "body 90 bytes", "payload offset 0", "<Support"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// The compact E1/E320/E330 builds report <ftp>0</ftp> and refuse every FTP
// request; an FTP-capable camera reports a bitmask; a camera that leaves
// the element out has said nothing, and must not be read as having no FTP.
func TestLacksFTPOnlyOnAPositiveNo(t *testing.T) {
	for _, tc := range []struct {
		doc  string
		want bool
	}{
		{`<body><Support version="1.1"><ftp>0</ftp></Support></body>`, true},
		{`<body><Support version="1.1"><ftp>14311</ftp></Support></body>`, false},
		{`<body><Support version="1.1"><rtsp>1</rtsp></Support></body>`, false},
	} {
		s, err := ParseSupport([]byte(tc.doc))
		if err != nil {
			t.Fatal(err)
		}
		if got := s.LacksFTP(); got != tc.want {
			t.Errorf("%s: LacksFTP = %v, want %v", tc.doc, got, tc.want)
		}
	}
}

// Behind an NVR the speaker is the channel's, not the recorder's: the NVR
// itself reports audioTalk 0, the fisheye's and pano's channels ipcAudioTalk
// 1, the RLC-810As' 0 (#66).
func TestCanTalkOnReadsEachChannelBehindAnNVR(t *testing.T) {
	raw, err := os.ReadFile("testdata/nvr-support.bcxml")
	if err != nil {
		t.Fatal(err)
	}
	s, err := ParseSupport(raw)
	if err != nil {
		t.Fatal(err)
	}
	if s.CanTalk() {
		t.Fatal("the NVR itself reports a speaker; the fixture is not what this test is about")
	}
	for ch, want := range map[int]bool{3: true, 7: true, 1: false, 2: false, 0: false, 11: false, 12: false} {
		if got := s.CanTalkOn(ch); got != want {
			t.Errorf("channel %d: CanTalkOn = %v, want %v", ch, got, want)
		}
	}
}

// While the NVR was starting, every channel read ipcAudioTalk 1 with nothing
// else set. A channel that describes no camera is not believed.
func TestCanTalkOnIgnoresAChannelThatDescribesNoCamera(t *testing.T) {
	booting := []byte(`<?xml version="1.0" encoding="UTF-8" ?><body><Support version="1.1">` +
		`<channelNum>12</channelNum><audioTalk>0</audioTalk>` +
		`<item><chnID>3</chnID><ipcAudioTalk>1</ipcAudioTalk><encCtrl>0</encCtrl></item>` +
		`</Support></body>`)
	s, err := ParseSupport(booting)
	if err != nil {
		t.Fatal(err)
	}
	if s.CanTalkOn(3) {
		t.Fatal("an empty channel reading ipcAudioTalk 1 was taken as a speaker")
	}
}

// A camera on its own still answers with its own audioTalk, whatever its
// channel item says.
func TestCanTalkOnAStandaloneCameraIsItsAudioTalk(t *testing.T) {
	for _, tt := range []struct {
		talk string
		want bool
	}{{"1", true}, {"0", false}} {
		s, err := ParseSupport(supportXML(tt.talk, "0"))
		if err != nil {
			t.Fatal(err)
		}
		if s.CanTalkOn(0) != tt.want {
			t.Errorf("audioTalk %s: CanTalkOn(0) = %v, want %v", tt.talk, s.CanTalkOn(0), tt.want)
		}
	}
}
