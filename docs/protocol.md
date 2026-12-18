# Baichuan, as observed on the wire

What we learned implementing reostream, verified against captures from real cameras.
Where this disagrees with `neolink/dissector/protocol.md`, this file is what the cameras
actually did (firmware v3.5.1, 2026-09).

## Handshake

| # | Dir | ID | Class | Body |
|---|-----|----|-------|------|
| 1 | C→S | 1 | `0x6514` | **empty**: an encryption-negotiation probe, bytes 16/17 = `0x12`/`0xdc` |
| 2 | S→C | 1 | `0x6614` | BC-encrypted XML: `<Encryption><type>md5</type><nonce>…</nonce>` |
| 3 | C→S | 1 | `0x6414` | BC-encrypted XML: `<LoginUser>` |
| 4 | S→C | 1 | `0x0000` | BC-encrypted XML: `<DeviceInfo>` |
| 5+ | both | any | n/a | **AES** from here on |

The docs describe a legacy login carrying MD5 credentials as the first message. That
message exists but is not on the path to a working session; the probe is. The docs also
describe negotiation values `0x01`–`0x03`; this firmware uses `0x12`.

Credentials are `MD5(value + nonce)`, uppercase hex, **truncated to 31 characters**, with
a `<userVer>1</userVer>` alongside.

## Encryption

- **BC cipher** (handshake only): XOR with key `1f2d3c4b5a6978ff`, rotated by the header's
  encryption offset, every byte also XORed with the low byte of that offset.
- **AES** (everything after login): AES-128-CFB, IV `0123456789abcdef`, key = the first 16
  characters of the uppercase hex `MD5(nonce + "-" + password)`.

The encryption-offset field is structured: `[channel, stream, counter, handle]`
little-endian, where the counter increments once per outbound request and the stream id
is 0 main, 1 sub, 4 extern. A recorder also serves `mobileStream`, the Reolink app's Fluent
view of a dual-lens camera's second lens beside `externStream` for Clear (an RLN36, #31); its
handle there was `2<<8 | channel`, so 2 is taken as its stream id.

## Media framing

This is the part no document describes, and getting it wrong looks like it almost works.

**A media packet begins at the start of a message whose extension header declares
`<binaryData>`, and continues through the following messages.** Bytes between the
packet's declared end and the end of its final message are filler.

The presence of an extension header is not the boundary, only `binaryData` is. Most
cameras send an extension on the first message of a packet and nothing at all on the
continuations, so the two rules look identical. The 2560x2560 fisheye and the dual lens
pano do not: they put an extension carrying `<checkPos>` and `<checkValue>` on every
continuation message. Reading those as boundaries discards the partial frame on every
message, so a 940 KB keyframe spanning hundreds of messages never completes. Both
cameras log in, answer pings and move 6 Mbps while delivering zero decoded frames.

Do not byte-scan for packet magics to resynchronize. Filler can contain a byte sequence
that looks like a magic, and large frames span many messages. Framing on the message
model gives zero resync on both codecs; scanning gave 1,137 stray bytes on a 900 KB H.264
capture and 22,667 on 8 MB of HEVC.

**Payloads are partly encrypted.** A media message's extension XML carries
`<encryptLen>N</encryptLen>`: the first N bytes of that message's payload are AES
encrypted, the rest is plaintext. Decrypting them turns random-looking bytes into the
`00dcH264` / `05wb` magics.

**A frame's size field does not count the metadata prefix.** Between a packet header and
the first NAL start code sit 80 to 352 bytes of camera metadata, varying frame to frame on
the same stream, so a packet occupies `hdr + prefix + size` bytes. Do not assume a bound:
a search capped at 256 bytes covered the fisheye and then cut every longer-prefixed frame
on the pano's substream, reintroducing the same corruption on one stream out of ten. Most cameras here send no prefix on H.264
and the two lengths agree, which is why the difference stayed hidden; the pano's HEVC and
the fisheye's H.264 both carry one.

Getting this wrong is quiet. Trimming to the first start code fixes what the decoder is
handed but not what is consumed, so the packet is short by the prefix and the last bytes
of every frame are dropped as filler. The picture still decodes, missing only its bottom
macroblock rows: a 20-second fisheye capture gave 532 `error while decoding MB x 141..159`
lines, all in the last 12% of the frame. Counting the prefix takes both that and the
residual HEVC `cu_qp_delta out of range` errors to zero.

Packet header layouts are as `mediapacket.md` describes: I frames 32 bytes, P frames 24,
audio 8, info variable. The camera's `microseconds` field is real and monotonic: emit it.

## Streams

`mainStream`, `subStream` and `externStream`. The third is the "balanced" stream, absent
from the Reolink UI, and it works: 896x512 H.264 on a camera whose main stream is
3840x2160 HEVC. The firmware also carries `EXTERNSTREAM_720P_SET`, so its resolution is
settable.

**One connection per stream, not per camera.** Main, sub and extern can be streamed
simultaneously. A camera also serves several previews on one connection the way a
recorder does (below): an FE-P fisheye sent main at 25 fps and sub at 15 fps side by side
on one connection, and a second camera main and sub at 20 fps each (2026-11-30), each
with its own keyframes and no message crossing over. A D800 V2 on firmware 3.1 allows only
one connection and resets every other at negotiation (#44), so its streams have to share.

**A recorder streams many channels on one connection.** Each preview request is
answered by media messages carrying the request's own encryption offset, channel,
stream id and counter alike, so the channel and stream bytes say which preview a message
belongs to. On an RLN8-410 (3.5.1.368, 2026-10-28) channel 1 main (3840x2160 HEVC, 25 fps)
and sub (896x512 H.264, 15 fps) ran together on one connection at full rate, and ten sub
previews on one connection all ran at 15 fps. Two requests for the same channel and stream
are both served, as separate copies distinguishable only by the counter byte, so a client
should ask once and fan out. The recorder sends a preview's info packet (picture size) once,
when it starts; a second reader joining later needs it handed over. Asking for an empty
channel gets status 400 and nothing else. The recorder's limit is on connections: a user's
RLN8-410 took about ten, and reset the eleventh and twelfth during negotiation.

## Sessions

Closing must send the stream-stop message; that is what releases the camera's session.
A client that vanishes without it leaves that stream refusing connections for minutes.
Verified: three back-to-back connect/stream/close cycles with no delay all succeeded.

The camera times out a session it stops hearing from (its firmware logs
`session:%u login timeout`), and the official NVR heartbeats continuously. A ping every
10s is sufficient today, and remains what this project uses. See the heartbeat section.

## Two-way audio

Three messages: 10 `TalkAbility` asks what the camera accepts, 201 `TalkConfig` opens a
session, 202 `Talk` carries the audio. All eight cameras here report `talk`, and all eight
answered TalkAbility with the same single option: `adpcm`, 16000 Hz, 16 bit precision,
mono, `lengthPerEncoder` 1024, duplex FDX. Ask anyway. The reply is a list precisely
because a different model can offer something else, and the fisheye already differs in one
respect, offering `mixAudioStream` alongside `followVideoStream`.

`lengthPerEncoder` counts samples, so a block is 1024 samples: a four byte preamble
carrying the decoder's starting predictor and step index, then 512 bytes of packed
nibbles. The preamble describes the state at the *start* of its own block, not the state
left after it, so a decoder can begin at any block.

Audio rides in the same media packet framing the camera sends its own audio in: the magic,
the payload length twice, then a four byte inner header of `00 01` and the DVI4 block
size. A capture of a camera's own AAC confirms the doubled length field, both copies
carrying 519 for a 527 byte packet.

**Two things get a TalkConfig refused with status 400, and neither is guessable.**

First, the XML has to match the camera's own byte for byte. The declaration carries a space
before `?>`, and every element sits on its own line with a trailing newline at the end. The
dissector records a 104 byte extension and a 394 byte TalkConfig; those two numbers only
add up in exactly that form. A compact document is *accepted* for a TalkAbility query and
refused for a TalkConfig, so leniency varies by message and matching the camera exactly is
the only safe rule.

Second, a message with both an XML header and a second section seals them separately, each
as its own cipher stream from the fixed IV. Sealing the body as one continuous stream is
refused, and so is leaving the second section in plaintext.

That last rule applies to a TalkConfig, whose second section is another XML document. It
does **not** apply to a Talk, whose second section is media: media is plaintext unless the
extension declares `<encryptLen>`, exactly as it is in the audio and video the camera
sends. Getting this backwards is silent. The camera accepts every packet, reports no error,
and plays nothing, so the only way to tell is to listen.

## Verifying that a camera actually spoke

Nothing on the wire tells you. The way to check without standing next to the camera is to
listen on the camera's own audio stream with a bandpass filter at the tone being sent,
against a baseline recorded with nothing playing, and to do the same on other cameras in
the building at the same time.

Measured here, sending three tones to the fisheye, mean level in a 25 Hz band at 784 Hz:

| camera | baseline | while talking | change |
|---|---|---|---|
| fisheye, the one talking | -59.5 dB | -29.6 dB | +29.9 |
| lounge | -59.0 dB | -25.7 dB | +33.3 |
| shop_front | -74.5 dB | -51.8 dB | +22.7 |
| back_door | -51.4 dB | -47.9 dB | +3.5 |

Three cameras heard it, which is the point of the test: a camera mixing the audio into its
own stream digitally, rather than playing it, would move only its own number. It is a real
sound in the room.

The talking camera hearing it *less* than a neighbor is placement, not echo cancellation:
the camera cancels nothing itself. Its own microphone carries its speaker at full strength,
both in its stream's audio and in the talk return below; the Reolink app cancels the echo
on the phone.

## The talk return

In full duplex (`FDX`) with `mixAudioStream`, the camera sends message 202 back from the
talk open on, every 64 ms, whether or not anything is being sent to it (an FE-P fisheye,
12-01). Each payload is 4160 bytes, plaintext:

| offset | contents |
|---|---|
| 0 | `01dc` `H264`: a P frame's media header, though nothing in the block is video |
| 8 | 4096, the length after the inner header (u32 LE) |
| 12 | 40, the inner header's length |
| 16 | microseconds, stepping 64,000 a block |
| 24 | inner header: `f9 23 00 02 04 00` `NONE`, then a table of 0x800 byte sections |
| 64 | 1024 samples, s16le at 16 kHz: the microphone |
| 2112 | 1024 samples: what the speaker played, all zero while it plays nothing |

Measured with a 1 kHz tone at amplitude 6000 through the speaker: the second section came
back at RMS 4263, the tone as sent; the first at RMS 14740, the room plus the tone 78.7 dB
over its quiet level. That pair is what an echo canceller needs, and it is how the Reolink
app keeps a talker from hearing themselves. A client that reads none of it must still drain
the connection: two messages every 64 ms fill a 256 message buffer in about 8 s.

Status is a 16 bit little endian field at bytes 16 and 17, not two independent bytes.
Reading it a byte at a time turns 400 into 144 and hides what the camera is telling you.
200 is success, 400 is a request it could not parse, and 422 means the camera will not open
a talk session.

**A 200 here does not mean the camera can speak.** Six of the eight cameras have no
speaker, and each accepted a TalkConfig once, with status 200, before returning 422 to
every later attempt and never making a sound. Only the two with a speaker work repeatedly.
`talk` in GetAbility is present on all eight and is not the capability to test; the audio
output cluster is (`alarmAudio`, `customAudio`, `supportAudioPlay`), and it names exactly
the two that work.

## The heartbeat, message 5, and a wrong id that survived a plausible story

**Message 5 is `replay start`. The Baichuan heartbeat is message 0.** Both come from the
dispatch table in the NVR's camera-facing client, which lists 183 ids by name; the
HomeHub Pro's client lists 240. See `docs/control.md`.

I first had the heartbeat as message 5. I'm keeping the correction here instead of
quietly changing the number, because I got it wrong carefully and it held for days.

The reasoning was: `bc_module::heartbeat` in `libbase.so` sets up its send with an id in
r2, and its failure path calls `rpc_msg_name(5)` to name the message it could not send.
`rpc_msg_name` takes a message id, so 5 is a message id. Every step of that is true.

The error is that there are **two numbering schemes in the same binaries**, and
`rpc_msg_name` reads the wrong one for this purpose. Alongside the Baichuan dispatch
table there are 724 `MSG_*` strings belonging to the device's internal IPC bus. Index 5
of that pool is `MSG_APP_HB`, an application heartbeat on a message bus that never
reaches the wire. The name matched, so the id looked confirmed.

That also explains the symptom this section documented and could not account for.

**Every camera answered 421.** They were being asked to begin playback of recorded video
on a connection with no replay session, and declining. Not a heartbeat they would not
serve, a different message entirely. The observation that the document was understood
and the camera was "declining for some other reason" was right; the other reason was that
the document had nothing to do with the id it was sent under.

The shape observations still stand and are now easier to read: as a single body it
answers 421, as an extension plus a body it answers 400. A configuration *write* is the
other way round, single section 421 and two sections accepted, so framing is per message
and cannot be generalized from one.

The `HeartBeat` document itself was read out of the firmware and is probably accurate: an
empty `<HeartBeat version="1.1"/>` request, with a reply carrying `size`, `sec`, `usec`,
`overlapCount` and `delay`. It has never been sent under an id that would accept it.

The 10 second ping has kept sessions alive across a fully cut over fleet for as long as
this project has run, and it stays. Nothing depends on the heartbeat.

## Day and night mode, message 296

A camera with `<report>1</report>` in its Support item (the fisheye here,
FE-P) pushes a `DayNightEventList` on message 33 when its sensor switches,
`<switching>1</switching>` then `0`, and once on each new alarm session at
night. The Duo 3 PoE and the RLC-810A, which lack that element, push nothing:
about 140 alarm sessions on the Duo 3 through dusk carried only 33, 78, 79 and
291, and the 810A switched both ways under room lights with no push.

All three answer message 296, the day and night threshold read, with the mode
they are in now beside the threshold:

    <DayNightThreshold version="1.1"><channelId>0</channelId>
    <threshold>custom</threshold><stat>night</stat>
    <thresholdval><min>0</min><max>100</max><cur>50</cur></thresholdval>
    </DayNightThreshold>

`stat` followed the 810A's switch within the 2 s it was polled at, lights off
and on, and read night on the fisheye 4 s after its push. A read with the login
takes 30 to 50 ms on the Duo 3. The CGI `GetIrLights` value is not the mode: it
stayed `Auto` on the 810A through a switch to night, and reads `On`, outside
its own range, on the Duo 3 at dusk.
