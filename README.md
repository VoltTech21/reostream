# reostream

A camera proxy for Reolink cameras. It sits between your cameras and Frigate (or any
NVR), pulls video over Reolink's own Baichuan protocol, and serves it as RTSP and HTTP
MPEG-TS.

It does not replace Frigate. Frigate still does detection and recording; reostream only
changes where Frigate gets the video from.

```
Reolink cameras --Baichuan--> reostream --RTSP--> go2rtc / Frigate / Blue Iris
                                        --HTTP--> mpv / VLC / scripts
```

## Why

Reolink's RTSP server is broken on some models. On a Duo 3 it gave green blocks, gray
frames and smearing. Same camera, same encoder, same thirty minutes, both transports:

| transport | segments | segments with bitstream errors |
|---|---|---|
| Baichuan | 184 | 0 |
| RTSP | 178 | 147 |

Reolink's own NVR looks fine because it uses Baichuan, not RTSP. A fisheye here also loses
about 21% of its frames over RTSP. Method in `docs/measurements.md`.

Neolink did this first and made the protocol understandable. It has had no commits since
January 2025. reostream is a new implementation, not a fork.

## Quickstart

```
docker run -d --name reostream --restart unless-stopped \
  --network host \
  -v reostream-data:/data \
  ghcr.io/volttech21/reostream:latest

docker logs reostream
```

Host networking lets reostream see your real network: it finds cameras on its own
(battery ones too), and cameras can upload clips to it. Where you can't use it, map the
ports instead: `-p 8560:8560 -p 8561:8561 -p 8562:8562 -p 2121-2131:2121-2131` (plus `-p 8563:8563` if you turn on ONVIF for Frigate PTZ).

1. The log prints a one-time token. Open `http://<host>:8562/claim` and paste it.
2. Keep the password it gives you.
3. Add cameras: the page searches your network and lists what it finds. Enter a password
   for each one you want. Port 9000 on a wired camera must be reachable; it is on by
   default.

Your streams are at `rtsp://<host>:8561/<camera>` and `http://<host>:8560/<camera>.ts`.

On Unraid, install **reostream** from Community Apps. Prefer compose, a plain binary or systemd? See `docs/setup.md`.

![Status page](docs/images/status.png)

## Using it with Frigate

Feed go2rtc from reostream's RTSP, and point Frigate at go2rtc. One camera connection
then serves detect, record and live view.

```yaml
go2rtc:
  streams:
    driveway:
      - rtsp://reostream:8561/driveway
      - rtsp://reostream:8561/driveway_opus
    driveway_sub:
      - rtsp://reostream:8561/driveway_sub

cameras:
  driveway:
    ffmpeg:
      inputs:
        - path: rtsp://127.0.0.1:8554/driveway_sub
          input_args: preset-rtsp-restream
          roles: [detect]
        - path: rtsp://127.0.0.1:8554/driveway
          input_args: preset-rtsp-restream
          roles: [record, audio]
```

The `_opus` line is optional; it gives browsers and apps audio in live view. It is the
camera's sound as Opus, which WebRTC needs, made by reostream only while someone is watching,
in place of the `ffmpeg:driveway#audio=opus` line go2rtc setups usually carry (an ffmpeg
process per camera). It also keeps your own voice out of the live view while you talk
through the camera, which the ffmpeg line cannot. An existing ffmpeg line keeps working.

Name the go2rtc stream exactly like the Frigate camera (`driveway` above). Frigate's own
page can pick another stream through `live.streams`, but the Advanced Camera Card in Home
Assistant ignores that and asks go2rtc for the camera's name, so a different name gives a
blank card.

If Frigate runs on Docker's default bridge network and reostream on host networking,
`127.0.0.1` inside the Frigate container is the container itself, not the host, and gives
"connection refused". Use the host's LAN address in the go2rtc URLs instead.

If a camera's main stream runs at about half its frame rate, look at its **Frame Rate Mode**
in the Reolink app or on its Settings tab: on Auto some cameras lower the frame rate in
low light. Set it to Constant.

Read RTSP over TCP, which go2rtc and Frigate's presets do. Over UDP a big keyframe is
hundreds of packets and losing any one damages the frame: a 16 MP Duo 3 main stream read
over UDP had 101 of 394 frames damaged even on loopback. When recordings show green or gray
smears, look at go2rtc's `/api/streams`: a reader's `senders` show a `drops` count (left out
while it is zero), which is where frames dropped on the way to Frigate show up, since
neither reostream nor Frigate logs them.

Without go2rtc, Frigate can read `http://reostream:8560/driveway.ts` directly.

The streams are open to your network by default. To ask for a login, set `username` and
`password` under `[rtsp]` (it covers ports 8560 and 8561) and use
`rtsp://user:password@reostream:8561/driveway`; see `docs/setup.md`.

## Endpoints

| RTSP, port 8561 | HTTP, port 8560 | |
|---|---|---|
| `/<cam>` | `/<cam>.ts` | main stream |
| `/<cam>_sub` | `/<cam>_sub.ts` | sub stream |
| `/<cam>_extern` | `/<cam>_extern.ts` | extern: the middle stream (about 896x512 H.264) most clients never offer |

Also on port 8560:

| | |
|---|---|
| `/<cam>.keyframe` | latest keyframe, raw |
| `/<cam>.frames` | raw access units with a small header, for your own decoder; see `docs/setup.md` |
| `/<cam>.still.ts` | the latest keyframe as a one-frame MPEG-TS; never touches the camera |
| `/api/status` | per-stream JSON: connected, fps, bitrate, clients, reconnects, last error |
| `/metrics` | the same for Prometheus |

## What it does

- One connection per stream, held open whether anyone is watching or not.
- Timestamps from the camera's own clock, so frame rates come out right.
- A slow client is disconnected, never buffered. No client can stall a camera.
- New clients start at a keyframe. Audio is carried when the camera sends it.
- Two-way audio: on cameras with a speaker, Frigate's talk button works through it.
- The camera's own detections (motion, person, vehicle, animal) go to MQTT and to Frigate
  as events, so a small box can lean on the camera instead of decoding everything.
- Apple Home: the cameras show in the Home app as one HomeKit bridge, with live video,
  pictures and motion sensors, no Homebridge needed.
- Recordings from the camera's SD card, and a small FTP receiver that keeps a copy of each
  clip the camera uploads.
- Battery cameras: found by their own UDP search, woken only while someone is watching,
  battery level shown without waking them. Ones paired to a Home Hub sleep too, with
  `battery = true`.
- Sessions are closed cleanly. A camera left with an open session refuses connections
  for minutes.
- A web page on port 8562 for status, live view, config, logs and camera settings.

No ffmpeg, GStreamer or RTSP server in the serving path.

## Tested on

On my own cameras:

| Model | Count | Firmware |
|---|---|---|
| RLC-810A (8 MP bullet) | 6 | v3.1.0.956_24022103 |
| FE-P (fisheye) | 1 | v3.0.0.5336_2509021915 |
| Duo 3 PoE (dual lens panorama) | 1 | v3.0.0.5049_2506302188 |
| TrackMix PoE (PTZ, auto tracking) | 1 | v3.2.0.5931_2601294931 |
| Argus PT Ultra (battery, Wi-Fi) | 1 | v3.0.0.5808_26041006 |

reostream has been the only video path for this fleet's Frigate since September: 23
streams, 82 Mbps, about 65% of one core of a 2012 Xeon (E5-1650), about 70 MB of memory. Numbers in
`docs/measurements.md`.

Reported working by users (thank you!):

| Model | What works | Reported in |
|---|---|---|
| RLC-833A (v3.1.0.3016) | video, two-way talk | GitHub #18 |
| E1 Pro (v3.1.0.1414, v3.0.0.183) | video, two-way talk, Frigate, behind an NVR | GitHub #18, #49, Discussion #11 |
| E1 | video, Home Assistant, UniFi Protect, Scrypted | GitHub Discussion #63, Reddit |
| E1 Zoom 8 MP (v3.2.0.6932) | video (4K H.265 main and sub), two-way talk, pan/tilt, Frigate | Reddit |
| E1 Zoom (IPC_515SD6, v3.0.0.2356, 3 cameras) | video (main, sub, extern) | GitHub #1 |
| RLC-822A (v3.1.0.1643, 6 cameras) | video | GitHub #1 |
| Video Doorbell PoE (D340P, v3.0.0.6460) | video, audio, two-way talk | GitHub #1, #45, Reddit |
| Video Doorbell (wired 2K) | video | Reddit |
| Video Doorbell Wi-Fi (2nd gen, v3.0.0.7106) | video (main, sub, extern), motion, two-way talk (silent on v3.0.0.6460) | Reddit, GitHub #7, #36 |
| Battery Video Doorbell (2nd gen, v3.0.0.7261) | video by UID, always_on, motion clips | GitHub #22, Discussion #11, Reddit |
| CX820 | video | Reddit |
| Duo Floodlight Wi-Fi v2 | video | Reddit |
| Duo Floodlight (4608x1728) | video (main and sub), audio, two-way talk, Frigate | Reddit |
| Duo Floodlight PoE (F750P) | video, person and vehicle events to Frigate | GitHub #26, Reddit |
| Duo 4K Wi-Fi (3 cameras) | video | Reddit |
| RLC-811A (v3.1.0.4695) | video, audio | Reddit |
| Lumus Pro (v3.2.0.4243) | video, audio, two-way talk (Frigate: NVIDIA decoding works; on Intel, hardware decoding off for it) | GitHub #17, Reddit |
| Lumus (v3.1.0.5047) | video (main, sub, extern; behind an NVR), Frigate | GitHub #29, #62 |
| RLC-410-5MP | video (Frigate) | Reddit |
| RLC-420 | video (Frigate) | Reddit |
| RLC-420-5MP | video (Frigate) | Reddit |
| RLC-422 | video (Frigate) | Reddit |
| RLC-510 | video (Frigate) | Reddit |
| RLC-510A | video (Frigate) | Reddit |
| RLC-511 | video (ZoneMinder) | Reddit |
| RLC-520 | video (ZoneMinder) | Reddit |
| RLC-520A (v3.2.0.5180, v3.0.0.4348) | video (Frigate), behind an NVR | Reddit, GitHub Discussion #11 |
| RLC-411A (6 cameras) | video (main and sub, behind an NVR, Frigate) | GitHub #49 |
| Duo PoE | video (Frigate) | Reddit |
| Duo 2 PoE (v3.0.0.5586) | video (main and sub, Frigate) | GitHub #25, #33, Reddit |
| E1 Outdoor | video (Frigate) | Reddit |
| E1 Outdoor SE PoE | video | Facebook |
| FE-W | video (Frigate) | Reddit |
| CX810 (v3.1.0.6126) | video, audio | Reddit |
| RLC-522 (v3.0.0.757, 4 cameras) | video (main and sub, Frigate) | GitHub #35, #40 |
| RLC-820A | video | Reddit |
| RLC-510WA (Wi-Fi, v3.0.0.4348) | video | Reddit, GitHub Discussion #11 |
| RLC-823S2 (v3.1.0.5714) | video (Frigate) | GitHub #33 |
| RLC-823A | video, siren | GitHub #53, #56 |
| Elite Floodlight (Wi-Fi, v3.2.0.6530) | video (main and sub, Frigate), UniFi Protect, Scrypted | Reddit, GitHub #45 |
| Elite Pro Floodlight PoE | video (Frigate; the full 16 MP arrives sideways, see docs/setup.md) | GitHub #15, #45 |
| Solar Floodlight Cam (battery, Wi-Fi; v3.0.0.6133) | video on demand, live motion from waking, Frigate | GitHub #36 |
| Argus 4 Pro (battery, v3.0.0.6066) | video by UID, always_on, Frigate | GitHub Discussion #11 |
| Argus MagiCam (battery) | video, snapshots (a camera bound to a Reolink cloud account has to be set up local only) | GitHub #28, Reddit |
| Argus Solar (battery, v3.0.0.6390) | video | GitHub #28, #30 |
| Duo 3 PoE (v3.2.0.5770) | video (main, sub, extern), audio | Reddit |
| Duo 3V PoE | video | Facebook |
| RLC-1224A (12 MP, 3 cameras) | video at full resolution (Frigate) | Reddit |
| RLC-410W (v3.0.0.331) | video | GitHub Discussion #11 |
| D400 | video (main only) | Reddit |
| D800 (v3.1.0.2379, v3.0.0.82) | video (main; it allows one connection at a time) | GitHub #44, Discussion #11 |
| P430 | two-way talk | Reddit |
| TrackMix Wi-Fi (v3.0.0.5428) | video (main and zoom), Frigate, UniFi Protect, Scrypted | GitHub #2, #21, Reddit |
| TrackFlex (behind an NVR) | video (main, sub, zoom, zoom sub) | GitHub #31 |
| Omvi X16 PoE (v3.2.0.7318) | video (main, sub, zoom, zoom sub), audio on sub and zoom, person and animal sensors in Home Assistant, Frigate | GitHub #42 |
| Omvi 2i PoE (v3.2.0.7034) | video (all four streams), audio, Frigate | GitHub #42 |
| Omvi 3i PoE | video (wide lens), Frigate | Reddit |
| Home Hub (v3.3.0.601) | its cameras' main and sub streams, by channel | GitHub #27 |
| RLN8-410 NVR (v3.5.1.368, v3.6.5.562) | its cameras' main, sub and extern streams by channel, Frigate | GitHub #20, #49, Reddit |

Your camera not here? Open an issue with the model, firmware and what worked,
and it goes on the list.

## Camera control

Each camera has a page with three tabs:

- **Live:** the player, stream picker, pan/tilt with presets, talk, snapshot, floodlight,
  and every stream URL to copy.
- **Recordings:** clips from the SD card on a timeline, plus clips saved by reostream.
- **Settings:** image, name and timestamp, encoding, lights, audio, pan/tilt (auto return,
  auto tracking), FTP, email and push alerts, network services, date and time, and every
  raw value for anything not covered. Instant settings save as you change them; ones that
  restart the stream or the camera ask first. A blue dot marks a setting changed from the
  camera's factory value, with a button to put it back. Settings can be copied to other
  cameras.

![Camera page](docs/images/camera.png)

`reocam`, a separate command line tool, reads and changes camera settings over the same protocol. Streaming does not
need it.

```
reocam -address 192.0.2.50 -password secret probe
```

`probe` reports which messages the camera answers. See `docs/control.md` for reading
and writing settings and what to watch out for.

## More

- `docs/setup.md`: other ways to run it, the config file, the control page, RTSP, the frames feed,
  recordings and saved clips, alerts, Apple Home, battery cameras
- `docs/control.md`: camera control with `reocam`
- `docs/protocol.md`: what the Baichuan wire actually does
- `docs/measurements.md`: how every number above was measured

reostream is free and always will be. If it saved you some headaches, you can
[buy me a coffee](https://buymeacoffee.com/volttech21).

## License

AGPL v3. Free to use, run and modify. If you distribute a modified version or run one as a
service for others, you must publish your changes.

A commercial license without that obligation is available. See `COPYRIGHT`.
