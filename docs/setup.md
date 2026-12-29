# Setup in detail

The README's Quickstart is enough for most installs. This page covers everything around it.

## Ways to run it

| Method | When |
|---|---|
| `docker run` (README Quickstart) | Default. amd64 and arm64 images. |
| `docker compose up` | Same image, using `docker-compose.yml` from this repo. |
| Static binary | No Docker. linux/amd64 and linux/arm64 on every release. |
| Mac | Native binary, darwin/arm64 and darwin/amd64 on every release, see below. |
| systemd | Plain Linux host, with `contrib/reostream.service`. |
| Unraid | Template in `contrib/unraid/`, see below. |
| Home Assistant OS | Add-on in `contrib/homeassistant/`, see below. |
| Build from source | Go 1.26, `go build ./cmd/reostream`. |

### Static binary

```
curl -fsSL -o reostream \
  https://github.com/VoltTech21/reostream/releases/latest/download/reostream-linux-amd64
chmod +x reostream
./reostream -data ./reostream-data
```

It prints the same claim token the container does. No runtime dependencies. The config
and pictures go in `-data`; without it, reostream uses `/data` if that folder exists (as
in the container) and otherwise `reostream-data` in the folder it was started from.

### Mac

Running reostream natively is the simplest way on a Mac. Docker Desktop works too, with
one extra setting for battery cameras (see below).

```
curl -fsSL -o reostream \
  https://github.com/VoltTech21/reostream/releases/latest/download/reostream-darwin-arm64
chmod +x reostream
./reostream -data ./reostream-data
```

Use `reostream-darwin-amd64` on an Intel Mac. Run it from Terminal: macOS keeps a
background process that no app vouches for off the local network (Privacy & Security >
Local Network), so started detached it finds nothing. A file downloaded with a browser
instead of curl may need `xattr -d com.apple.quarantine reostream` before it runs.

In Docker Desktop, a battery camera answers on a UDP port the container picks, and the
virtual machine Docker runs in forwards nothing there, even with host networking on. Set
`REOSTREAM_BATTERY_UDP_PORT` to a free port and publish that port, so the camera is told to
answer on it:

```
docker run -d --name reostream --restart unless-stopped \
  -p 8560:8560 -p 8561:8561 -p 8562:8562 \
  -p 41000:41000/udp -e REOSTREAM_BATTERY_UDP_PORT=41000 \
  -v reostream-data:/data ghcr.io/volttech21/reostream:latest
```

Use bridge networking (no `--network host`) and the same number on both sides of `-p`.
The setup page's battery camera search does not reach your network from inside Docker
Desktop, so add battery cameras by address. Wired cameras need none of this. Tested
2026-11-02 with Docker Desktop 29.3 on macOS 26.4.

A firewall on the host (ufw, firewalld) gets in the way of battery cameras the same way:
the camera answers on a UDP port reostream asks for, not the one the request went out from,
so the firewall sees an unrelated packet and drops it, and the camera never connects
("the camera did not answer in time"). Give reostream a fixed port with
`REOSTREAM_BATTERY_UDP_PORT=41000` and allow it, for example `sudo ufw allow 41000/udp`.

### systemd

Copy the binary to `/usr/local/bin`, create a `reostream` user, and install
`contrib/reostream.service`. It runs with `-data /var/lib/reostream`, which systemd
creates. Read the comment on `KillSignal` and `TimeoutStopSec` before changing either: if
the daemon is killed before it sends its stream-stop messages, the cameras refuse new
connections for several minutes.

### Test builds

`ghcr.io/volttech21/reostream:edge` is the next version before it is released: fixes
waiting for the next release, for anyone who wants one early and can report back. It is
tested like a release, but has not been out in the wild. Use `edge` in place of `latest`
in any of the commands above. Each test build is also tagged `edge-<commit>`, the version
the control page and logs show, so you can stay on one. Go back to `latest` any time; the
config is the same. The What's new note is off on test builds.

## Networking

Host networking (`--network host`, or `network_mode: host` in compose) is the default in
the README, `docker-compose.yml` and the Unraid template. With it, reostream sees your
real network, so:

- the setup page finds wired cameras by scanning for port 9000, and battery cameras by
  their UDP search, which only reaches the local network;
- cameras can upload clips to its FTP receiver (ports 2121-2131);
- the Home app finds the HomeKit bridge over mDNS, which does not cross a bridge network.

On bridge networking, map 8560, 8561, 8562 and 2121-2131, and add cameras by address if
the search does not find them.

## Docker volumes

- The container runs as uid 65532. A named volume (as in `docker-compose.yml`) just works.
  A bind mount to a host directory must be writable by that user:
  `chown -R 65532:65532 ./data` before the first run, or the claim fails to save.
- Camera hostnames are resolved with the DNS server Docker gives the container. If your
  host uses a local resolver (systemd-resolved's 127.0.0.53, for one), Docker falls back to
  8.8.8.8 and local names will not resolve: pass `--dns <your DNS server>`, use
  `--network host`, or put IP addresses in the config.
- Mount the whole data directory, not just `config.toml`. Saves are written to a temp
  file and renamed, which needs the directory to be writable.

### Unraid

reostream is in Community Apps: search for **reostream** in the Apps tab and install it.
The claim token is in the container's log (Docker tab, click the icon, Logs).

The template runs the container as `nobody:users` (`--user 99:100` under Extra
Parameters), the user that owns appdata on Unraid, so the folder needs no setup. A
template installed before v0.2.4 lacks that line: add `--user 99:100` under Advanced
View > Extra Parameters, or the claim cannot save its config.

Keep **Data** under `/mnt/user` (the default is `/mnt/user/appdata/reostream`). Any other
path that is not on the array or a pool is in Unraid's memory: Docker makes it as an empty
folder owned by root, and it is gone at the next reboot, so reostream asks to be claimed
again. reostream says so in its log and on the claim page when Data is in memory.

To add the template by hand instead, in the Unraid terminal:

```
wget -O /boot/config/plugins/dockerMan/templates-user/my-reostream.xml \
  https://raw.githubusercontent.com/VoltTech21/reostream/main/contrib/unraid/reostream.xml
```

Then Docker > Add Container, pick `reostream` from the template list, and Apply.
The claim token is in the container's log (Docker tab, click the icon, Logs).

### Home Assistant

Home Assistant OS and Supervised installs run reostream as an app (an add-on before
Home Assistant 2026.2), and its page opens in Home Assistant's sidebar. In **Settings >
Apps**, choose **Install app** to open the **App store** (before 2026.2: **Settings >
Add-ons > Add-on Store**), open the menu at the top right, choose **Repositories**, and add
`https://github.com/VoltTech21/reostream-homeassistant`. Then install **reostream** from the
store and start it.

There is no claim token to copy: the first visit through Home Assistant claims the
install, because Home Assistant has already signed you in. The add-on uses host
networking, so streams are on the Home Assistant host's address, ports 8560 and 8561, and
the page is also on its port 8562, where it asks for a password; set one under
Settings > Password to use it there. `contrib/homeassistant/reostream/DOCS.md` has the
details.

## Claiming

On first start there is no config. The log prints a one-time token
(`XXXX-XXXX-XXXX-XXXX`) and the URL to open. The token is held in memory only, so a
restart before claiming prints a new one.

The claim page fills in a random 16 character password. Keep it unless you have a reason
not to; a password you type must be at least 16 characters. Submitting writes
`/data/config.toml` and the page asks for that password from then on.

### Lost the password

The password is the `password` line under `[control]` in `/data/config.toml`. Change it
there, then restart. With the default named volume:

```sh
docker run --rm -it -v reostream-data:/data alpine vi /data/config.toml
docker restart reostream
```

Only change the line under `[control]`; the ones under `[[camera]]` are camera logins.
With no cameras added yet, it is simpler to start over:

```sh
docker rm -f reostream && docker volume rm reostream-data
```

then run it again and claim with the new token.

### A password from the environment

When the `[control]` `password` is `$NAME`, reostream reads it from that environment
variable. To change it, set the variable where reostream is started and restart it (for a
container, recreate it with the new value). Or change it under Settings > Password and tick
**Stop reading** the variable: the new password goes into `config.toml` and the variable is no
longer read, so remove it from the deploy, where it would still look like the password.

## Config file

Cameras can be added from the page or by editing `/data/config.toml`. When editing by
hand, add to the file that is there; do not replace it. A config without a `[control]`
section is treated as unclaimed and sends you back to the claim screen.

```toml
listen = "0.0.0.0:8560"

[rtsp]
listen = "0.0.0.0:8561"

[control]
listen = "0.0.0.0:8562"
password = "$REOSTREAM_CONTROL_PASSWORD"

[[camera]]
name = "driveway"
address = "192.0.2.50"
username = "admin"
password = "$REOSTREAM_DRIVEWAY_PASSWORD"
streams = ["main", "sub"]
rtsp = ["main", "sub"]
```

- A camera's `address`, `username` or `password`, the control `password`, the `[rtsp]` `username` or `password`, or the `[events]` `mqtt_user` or `mqtt_password`, starting with `$` is read from that environment variable. A variable that is not set stops startup with an error. For a value that really starts with `$`, write it twice: `password = "$$abc"` is the password `$abc`. The page's camera form reads the same way.
- Unknown keys are an error at startup, so a typo fails at boot instead of serving 404s.
- Saving from the page validates first and reloads only the cameras that changed.

### Sideways cameras

The 16 MP dual-lens cameras on Reolink's newer board (Duo 3 hardware IPC_NT17NA616MP, Elite
Pro Floodlight PoE, and the same board sold under other names) send their full 7680x2160
resolution turned 90 degrees, and tell the app to turn it back. reostream reads that at login
and, only while the picture really is taller than it is wide, turns it in its own player, its
snapshots and its recordings page: their lower resolutions and the sub stream are untouched.
What reostream serves (RTSP and the `.ts`) is left exactly as the camera sends it, so Frigate,
go2rtc and VLC see the full resolution sideways, 2160x7680.

For Frigate, the simplest is to drop the camera's main stream one setting to 4096x1152, which
these cameras send the right way up, or to keep the full resolution for recording and run
detect on the sub or extern stream, which are upright.

`rotate` turns a camera on purpose: `rotate = 90`, `180` or `270` (degrees anticlockwise). It
turns the picture in reostream's player and also writes an H.265 display orientation note
into the stream (not a re-encode), which ffmpeg, and so Frigate's detect, honors; browsers
and Frigate's recordings ignore it. Frigate sizes detect from the stream, which is tall, and
then squeezes the turned picture into it, so with `rotate` set also give detect a landscape
size in Frigate's config:

```yaml
cameras:
  duo3:
    detect:
      width: 1280
      height: 360
```

`rotate = 0` leaves a camera alone whatever it says.

### Home Hub and NVR cameras

A camera paired to a Reolink Home Hub or NVR is reached through the hub, as a numbered
channel starting at 0. Add one `[[camera]]` block per camera, all with the hub's address
and login, each with its own `channel`:

```toml
[[camera]]
name = "porch"
address = "192.0.2.20"
username = "admin"
password = "$HUB_PASSWORD"
channel = 0
streams = ["main", "sub"]

[[camera]]
name = "yard"
address = "192.0.2.20"
username = "admin"
password = "$HUB_PASSWORD"
channel = 1
streams = ["main", "sub"]
```

The Setup page's search does this for you: it finds the NVR or Home Hub, lists the cameras
on it by channel, and adds the ones you tick under the recorder's login. The blocks above
are the same thing written by hand. Searching again later lists the NVR's channels with
the ones already added marked, so a camera paired to it afterwards can be added the same
way.

A camera the search also finds on its own address is offered there unticked, with a
note naming its channel on the NVR, so each camera is added once. Through the NVR is the
better default: a camera serves two main stream connections, the NVR holds one, and
reostream going through the NVR leaves the other for the Reolink app. Added on its own
address, reostream takes that second one, and the app opening the camera directly in
Clear is refused. To switch a camera later, search again, tick the other way, and remove
the old one.
Every stream works through the recorder (main, sub, extern, and a dual-lens camera's zoom).
For `zoom_sub`, reostream asks the recorder for the second lens's Fluent stream, as the
Reolink app does on an RLN36. A recorder that sends nothing for it within 30 seconds is
remembered until reostream restarts, and `zoom_sub` then shows the same picture as `zoom`. The camera's settings page works too: each setting is read and written on that
camera's channel.
The pages that set the whole device (date and time, network ports) are refused for a
channel camera, because behind a recorder they would change the recorder itself. Tested on
an RLN8-410 with a TrackMix PoE.

A camera can be on an NVR and reostream at the same time. Each camera serves two main
stream connections, so an NVR recording main plus reostream fits.

#### Connections to the recorder

A recorder limits connections, not streams: one user's RLN8-410 held about ten and reset
the rest during login. reostream therefore runs a recorder's streams over a few shared
connections, four streams to a connection by default, the way the Reolink app runs every
channel it shows over one. Two streams that are the same channel and stream type are
fetched once. reostream finds out that an address is a recorder from its login reply;
a camera on its own still gets one connection per stream.

`-recorder-streams-per-connection N` changes the four; `0` goes back to one connection
per stream. Eight cameras with main and sub take four connections at the default.

Other things that log in to the recorder, each with a connection of its own:

- the camera's settings page, for each read or save, closed when it is done;
- two-way audio, for as long as someone is talking;
- the Setup page's probe, for a few seconds per stream it checks;
- alerts, one held connection for all of the recorder's cameras.

Leave room for those, and for the Reolink app, under the recorder's limit.

#### NVR and Home Hub auto-add changes camera passwords

With "Automatically add devices in LAN" on, a Reolink NVR or Home Hub adopts every camera
on its network that is still on the default login (admin, no password) and replaces that
camera's password with a random one it keeps to itself. Nothing says so, and removing the
camera from the NVR does not put the old password back. reostream then gets
"authentication failed (401)" from a camera that worked the day before.

To avoid it, give each camera a password before an NVR or hub goes on the same network, or
turn that switch off. To recover a camera it has already taken, either add the camera
through the NVR (its address and channel, as above, with the NVR's login), add it back to
the NVR and use the NVR's own camera settings to set a password you choose, or factory reset
the camera and set it up again with the NVR's switch off.

### A camera that allows one connection

Some cameras allow only one connection at a time: a D800 V2 on firmware 3.1 resets every
login after the first (#44). reostream normally opens one connection per stream, so such a
camera gets main and nothing else. With `one_connection = true` in its block, all of its
streams share one connection, the way a recorder's do. Adding the camera from the Setup page
notices this and sets it when main and sub both work that way.

```toml
[[camera]]
name = "d800"
# ...
streams = ["main", "sub"]
one_connection = true
```

While the camera streams, its one connection is taken, so anything that opens a connection
of its own still can't reach it: its settings pages, two-way audio, alerts and its SD card
recordings. A battery camera or one behind a recorder doesn't need this setting, and a
camera's zoom lens isn't served over a shared connection yet.

## Control page

The control port (8562) has a password unless you turn it off: remove `password` under
`[control]` and set `allow_no_password = true`, which only makes sense on a network you
trust, since anyone who reaches the page can see and change the camera logins. The
first-run page always asks for one, so this is done in config.toml. Setting a password on
the page later turns `allow_no_password` back off. The streaming ports (8560 and 8561) are
open unless you give them a login (see [A login for the streams](#a-login-for-the-streams)),
so you can also firewall them separately.

It shows each stream's state, plays it live, edits the config, tails the log, and has a
page per camera with Live, Recordings and Settings tabs. Settings > Integrations > Recorders writes
the stream URLs for Frigate, go2rtc, Blue Iris or Home Assistant, and can merge them into
a Frigate config you paste in, keeping its comments. Writes are labeled by how
sure we are they work (proven, unverified, known inert, unsafe), and a 200 from the
camera is shown as "accepted", not "confirmed", unless it was read back. See
`docs/control.md`.

`listen` without a password refuses to start unless `allow_no_password = true` is set.

### What adding a camera changes on it

When you add a camera by its address, reostream turns on only what it needs itself, and
only if it is off:

- The camera's web page (HTTPS, or HTTP on a camera without HTTPS), unless one of them is
  already on. Some settings (lights, the siren, the clock, auto tracking, auto return) only
  exist over its web API.
- RTSP, on a camera with a second lens (the TrackMix zoom), which falls back to the
  camera's own RTSP for that lens.

It never turns anything off, and it leaves ONVIF, RTMP and everything else as they are. If
you would rather it left the camera alone, untick the box on the add form; a setting that
needs the web page then says so, with a button to turn it on, and you can change any of
them under the camera's Settings > Network services.

### Intercom

**Intercom** in the menu talks on every ticked camera at once. Press Talk, then hold Push to
talk: each camera opens its own talk session, as Talk on its page does, and plays what you
say. Nothing comes back from the cameras. A camera that cannot be reached is named and the
rest carry on.

### Modes

**Modes** in the menu are named sets of switches applied in one go: push notifications,
siren on detection, recording to the SD card, email, FTP and reostream's own sound on
detection, each turned on, off or left as it is, on every camera or the ones you tick.
Home with the sirens and push off, Away with everything on, Night with only the outdoor
sirens. Apply one on the page, from Home Assistant's **Mode** select on the reostream
device, or by publishing its name to `<prefix>/mode/set`; the mode now on is published,
retained, on `<prefix>/mode`. Modes are kept in `modes.json` beside the config.

### Copying a schedule

Each schedule (recording, push, siren, tracking) has **Copy to other cameras**. It copies
every table of that schedule as saved on this camera. A table the other camera does not
have, or has with a different number of slots, is skipped and the copy says so.

### Behind a reverse proxy

To serve the page under a path rather than at the root of its own host, set
`base_path = "/reostream"` under `[control]` (or start with `-base-path /reostream`).
Links, redirects and cookies then carry that prefix. The proxy may forward requests with
the prefix or strip it; both work.

Behind Home Assistant's ingress the add-on starts reostream with `-ha-ingress`, which
takes the prefix from the `X-Ingress-Path` header and treats the request as signed in.
It does so only for a request whose connection comes from the Supervisor's ingress
proxy, 172.30.32.2; the header from anywhere else is ignored. Nothing but the add-on
should set that flag.

## RTSP

On by default at port 8561 (not 8554, which go2rtc uses). A camera's `rtsp` list names
which of its streams are served; cameras added from the page serve all of them. Remove
the `[rtsp]` section to turn it off.

Serves `rtsp://host:8561/<cam>`, `<cam>_sub` and `<cam>_extern`, plus `<cam>_zoom` and
`<cam>_zoom_sub` for a second lens (the TrackMix's zoom). TCP interleaved is the default; UDP is offered, but a lost packet is
a corrupt frame. Read over TCP (`-rtsp_transport tcp` for ffmpeg; go2rtc and Frigate's
presets already do): a 16 MP keyframe is hundreds of UDP packets, and a Duo 3 main stream
read over UDP had 101 of 394 frames damaged even on loopback. Frames dropped further on,
between go2rtc and Frigate, show only in go2rtc's `/api/streams`, as a `drops` count on a
reader's `senders`.

### The zoom lens

A two-lens camera (TrackMix, Omvi 3i and other two-lens models) says so when reostream logs in,
and its zoom lens is served as two more streams: `zoom`, at full size, and `zoom_sub`, small
(896x512 on a TrackMix, e.g. for Frigate's detect role).

- Adding the camera (Setup, or the network scan) lists both, ticked. Untick `zoom` if
  another app needs the camera's main stream: the camera serves its main streams to two
  viewers at most, and `main` and `zoom` are one each. `zoom_sub` costs no main slot.
- A camera already added without them: its Live tab offers **Add zoom_sub** and **Add zoom
  and zoom_sub**, and the Cameras page has a tick box for each. Either way they are added to
  the camera's `streams` (and its `rtsp` list, when it has one) and reostream reloads.
  Nothing is added until you ask.
- By hand: add `"zoom"` and/or `"zoom_sub"` to the camera's `streams` and `rtsp` lists.

A recorder asking for a stream that is not turned on gets a 404, and the log says which
streams that camera does serve and how to turn the missing one on. A stream that is on but
has had no video from the camera yet (both main slots in use elsewhere, say) is listed with
"(no video yet)", and asking for it says so instead.

### Sound for browsers (Opus)

Browsers' live view (WebRTC, which go2rtc and Frigate use) plays Opus, not the AAC the cameras
send. For each camera with its main or sub stream on RTSP, reostream also serves
`rtsp://<host>:8561/<camera>_opus`: the camera's sound alone, as Opus. Add it to the camera's
go2rtc stream beside the video:

```yaml
go2rtc:
  streams:
    driveway:
      - rtsp://reostream:8561/driveway
      - rtsp://reostream:8561/driveway_opus
```

go2rtc connects to it only when a viewer needs Opus, and reostream encodes only while someone
reads it, about 2% of a desktop core or 6% of a Raspberry Pi 4 core per camera. It replaces
the `ffmpeg:driveway#audio=opus` line, which ran an ffmpeg process per camera for the same job,
and unlike that line it keeps the talker's own voice out of the live view while they talk
through the camera (see Two-way audio). The streams Frigate records are unchanged. Behind an `[rtsp]` login, give go2rtc the login in
this URL too.

### A login for the streams

By default anyone who can reach ports 8560 and 8561 can watch. To ask for a login, add one
to `[rtsp]`; it covers both, RTSP (Basic or Digest) and the HTTP streams (Basic):

```toml
[rtsp]
listen = "0.0.0.0:8561"
username = "frigate"
password = "$REOSTREAM_STREAM_PASSWORD"
```

Restart after changing it. Set both or neither; `$NAME` is read from the environment like
the other passwords. Recorders then need it in the URL:
`rtsp://frigate:password@host:8561/driveway` or `http://frigate:password@host:8560/driveway.ts`.
Settings > Integrations > Recorders and each camera's Stream addresses (on its Encoding page) put it in for you, and the
Frigate config updater writes it into the config you paste. A password of letters and
digits saves escaping it in URLs.

`/api/status` and `/metrics` stay open, so a health check or Prometheus scrape does not need
it. The control page's live view is not affected: it plays through the page itself, behind
the control password. If you set `-stream-base` to point live view at port 8560 instead,
the browser will ask for the login there.

With the login set, port 8560 also serves a still from each camera:
`http://frigate:password@host:8560/driveway.jpg` (main) or `driveway_sub.jpg` (sub), the
camera's own JPEG, as the page's snapshot is. That is the **Still image URL** for Home
Assistant's Generic Camera, with **Basic** authentication and the same username and
password as its stream. A still asks the camera for a new picture, which wakes a battery
camera, so it is only there with a login; without one the address answers 404. A still is
reused for 5 seconds (60 seconds on a battery camera) before the camera is asked again, so
several dashboards open at once cost the camera one picture.

### Holding the last picture

A camera in privacy mode (the E1 series) stops sending video, and Frigate's ffmpeg keeps
restarting with "crashed unexpectedly" until it comes back. With `hold_picture = true` on
the camera, its RTSP streams keep showing the last picture, once a second, until live video
returns:

```toml
[[camera]]
name = "nursery"
# ...
hold_picture = true
```

It is off by default, because a frozen picture also hides a real outage. The control page
still shows the camera as disconnected while it holds.

### Two-way audio

On a camera with a speaker, each RTSP stream also offers a back channel (the RTSP
extension ONVIF defines for two-way audio), so Frigate's talk button works through go2rtc
with no extra config: no third stream, and nothing in Frigate's `onvif:` section, which is
for PTZ and autotracking and unrelated to this. Talk needs Frigate's WebRTC live view, as
it does for any camera. Only clients that ask for a back channel see it; ffmpeg and other
players get the same streams as before. A browser sends its microphone as Opus, wideband,
and reostream plays it at the camera's own 16 kHz talk rate, the same as the Reolink app
sends; a client that cannot send Opus falls back to G.711, at telephone quality.

reostream checks the camera's own hardware report before offering it. A camera without a
speaker never gets a back channel, because one that is sent a talk session anyway breaks
talk until it reboots. Behind an NVR or Home Hub the report is the camera's channel on the
recorder: the recorder says no speaker for itself, but yes for each channel whose camera
has one, and talk goes through the recorder to that camera. Speech is sent to the camera
over its own connection, opened when audio starts and closed a few seconds after it stops.

The camera's microphone hears its own speaker, so the talker's voice comes back in the
camera's sound about a second later. Live views keep it out. While a talk session is open,
the camera sends a copy of its microphone alongside what its speaker is playing, and
`<camera>_opus` (the sound go2rtc gives Frigate's WebRTC live view) and the Home app play
that copy instead of the stream's sound, silenced from where the speaker starts until its
echo has died away in the room (a few tens of milliseconds outdoors, a few hundred in an
echoey room). The talker never hears themselves, and the person at the camera is heard
between their sentences. A camera that sends no such copy gets the stream's sound muted
over the echo instead. reostream's own camera page does the same. Its Talk button opens a talk
session and shows Push to talk and End: while the session is open the page plays the
camera's microphone with the echo cut out in place of the stream's sound, Push to talk
sends your voice while it is held, and End, leaving the page or switching away from it
closes the session. A session closes by itself after 10 minutes.

The streams Frigate records keep both sides, as the camera's own recordings do. Frigate's
live view gets the echo kept out only through the `_opus` line (see Sound for browsers);
with the older `ffmpeg:<camera>#audio=opus` line, go2rtc makes its own Opus from the
recorded stream and the talker still hears themselves.

During talk the camera's sound comes from its raw microphone, before the camera's own
level control, so it can sound louder than the stream until talk ends. A camera also
pauses its stream's sound for under a second when a talk session opens and when it
closes; the copy played during talk does not, and the Home app keeps the pauses out of a
conversation by holding its talk session open until 20 s after the last word.

Talk gain turns speech up or down before it reaches the speaker, for the page's Push to
talk and the back channel alike: -12 to +12 dB in steps of 3, set on the camera's Settings >
Audio page or as `talk_gain_db` in its block. A limiter holds peaks at -1 dBFS whatever it
is set to. If talk sounds distorted, turn it down: a tester found full scale overdrove an
E1 Zoom's speaker, and -12 dB was clear and plenty loud.

```toml
[[camera]]
name = "porch"
# ...
talk_gain_db = -12
```

Save talk to Recordings, on the same Audio page or `record_talk = true` in the block, keeps
a copy of each talk session from the page. From Talk until End, reostream saves the
camera's sub stream, picture and sound, so a back-and-forth is one clip, up to 10 minutes,
and it shows in the camera's Recordings as a Talk clip as soon as the session ends. The camera's own microphone hears its speaker, so
both sides are in it (checked on two cameras with speakers; a camera that cancels its own
speaker would keep only the far side). Recording starts at the stream's
next keyframe, so the first second or two can be missed. Clips are kept in the data folder
under `talk/<camera>/`; nothing deletes them. It is off unless turned on, since it records
a conversation: check that's allowed where the camera is. Talk through a recorder's RTSP
back channel (Frigate's talk button) is not saved.

## Frames feed

`/<cam>.frames` on port 8560 streams one record per access unit, for clients that feed a
hardware decoder directly. Each record is a 20 byte big-endian header, then the payload
(Annex B video with parameter sets inline, or AAC):

| offset | type | field |
|---|---|---|
| 0 | 2 bytes | magic `RF` |
| 2 | u8 | version, 1 |
| 3 | u8 | kind: 1 keyframe, 2 inter frame, 3 AAC |
| 4 | u8 | codec: 1 H.264, 2 HEVC, 3 AAC |
| 5 | u8 | reserved |
| 6 | u16 | width, 0 until known |
| 8 | u16 | height, 0 until known |
| 10 | u32 | camera time in microseconds (wraps every 71.6 minutes) |
| 14 | u32 | payload length |
| 18 | u16 | server send time, epoch milliseconds mod 65536 |

A subscriber starts at a keyframe and skips to the next one if it falls behind. Served
for the streams in the camera's `rtsp` list.

## Recordings and saved clips

A camera with an SD card gets a Recordings tab: the days with footage, the day's clips on
a timeline filtered by type, and a player with download, in sub or main quality. Clips are
read off the card only when the tab is open.

reostream also has a small FTP receiver. Settings > Auto-save motion clips, switched on, points the
camera's own FTP upload at it, so each recording is copied here as it happens and kept for
a set number of days. Saved clips show first on the Recordings tab and play without asking
the camera. The button writes this section for you:

```toml
[ftp]
listen = ":2121"            # data ports 2122-2131
dir = "/data/clips"
keep_days = 14
```

## Alerts

The cameras' own detections (motion, person, vehicle, animal) are relayed as they happen.
Set it up under Settings > Integrations > Home Assistant, or in the config:

```toml
[events]
mqtt = "192.0.2.5:1883"           # reostream/<camera>/<motion|person|vehicle|animal> ON/OFF, retained, and /event as JSON
frigate = "http://192.0.2.5:5000" # each detection becomes a Frigate event on the camera of the same name
```

For Frigate, use its API port 5000 over plain http, not the `https://...:8971` address
you open in a browser: that one needs a login, and its certificate fails the check. Frigate's
Docker setup has to publish 5000 (`-p 5000:5000`, or `5000:5000` under `ports:`).

Wired cameras report their detections live. A battery camera reports motion through the
clips it uploads; see Battery cameras below.

### Home Assistant devices

With `ha_discovery = true` under `[events]` (or **Add the cameras to Home Assistant** under
Settings > Integrations > Home Assistant), each camera appears in Home Assistant as a device by itself, through
MQTT discovery, on the broker Home Assistant uses:

- a wired camera: Motion, Person, Vehicle and Animal binary sensors, and Face, Other object
  and Visitor (a doorbell press) from the first time the camera reports one;
- a battery camera: Motion, and its Battery level as a diagnostic sensor;
- a wired camera behind an NVR or Home Hub: the same as one on its own, heard on the
  recorder's one alert connection;
- a battery camera behind a Home Hub: Motion, only when it has a `motion_topic`.
- a pan/tilt camera, once reostream has read what it supports: PTZ left, right, up and down
  buttons, PTZ zoom in and out when it zooms, PTZ stop, and a PTZ preset select listing its
  saved presets. A button moves the camera one short step and stops by itself; the stop
  button ends a move to a preset. A preset saved in the Reolink app shows in the select
  within 15 minutes. A battery pan/tilt camera is never woken to read them: it gets the
  presets known from when it was last awake, and a button press wakes it, as the Live tab's
  pad does.

The configs are retained under `homeassistant/`, and every entity is available while
reostream's MQTT connection is up (`<prefix>/status`, online or offline, with a last will).
Removing a camera, or turning discovery off, removes its entities, as long as the broker
is still set.

reostream also appears as a device of its own with an update entity, so a new release shows
under Settings > Updates in Home Assistant with the start of its notes and a link. It reports
versions only; update reostream the way you installed it. To know the latest version it reads
GitHub's latest release four times a day, the only call reostream makes to the internet.
`update_check = false` under `[events]` (or unticking **Show new reostream versions in Home
Assistant**) stops that; the entity then shows only the installed version.

### Your NVR (`nvr`)

The floodlight, sound and mark rules below can follow your NVR's detections instead of
the camera's own. Pick the NVR under Settings > Integrations > **NVR**; it is heard over
the MQTT broker set on the Home Assistant tab.

- **Frigate** (the default) is heard on its own topics, with each object's label and zone,
  and the rule forms list its cameras, labels and zones.
- **Blue Iris**, **Home Assistant** or **Other** are heard on one topic with `{camera}` in
  it, by default `BlueIris/{camera}/alert` for Blue Iris and `nvr/{camera}/alert` for the
  rest. The payload is ON or OFF, a label (`person`), labels with scores as Blue Iris's
  `&MEMO` gives them (`person:87%,car:61%`), or JSON with `"on"` and `"label"`. An alert
  that names nothing counts as "any alert". In Blue Iris: camera settings, Alerts, On
  alert, an MQTT action with topic `BlueIris/&CAM/alert` and payload `&MEMO`, and On reset
  the same topic with `OFF`. An NVR that never sends OFF for a camera has each alert count
  for a minute.

```toml
[events]
mqtt = "192.168.1.10:1883"
nvr = "blueiris"
# nvr_topic = "BlueIris/{camera}/alert"   # the default for Blue Iris
```

Zones are Frigate's alone; a rule on another NVR is anywhere in the picture.

### Also mark other cameras (`also_mark`)

When one camera detects something, mark others for as long as it lasts: each marked camera
gets `<prefix>/<camera>/marked` ON over MQTT (OFF when it ends), an event with
`"kind": "marked"` and `"from"` on `<prefix>/<camera>/event` and the webhooks, and, with the
Frigate address set, a Frigate event on it labelled "from <camera>" with its recording.
Nothing is written to any camera. Set it in the table on the NVR tab, or:

```toml
[[camera]]
name = "driveway"
# ...
also_mark = ["backyard", "side_gate"]
# mark_by = "nvr"     # whose detections mark: "nvr" (the default with MQTT set) or "camera"
```

By the camera, plain motion does not mark; people, vehicles, animals and the rest do. A
camera that is being marked, or was in the last 10 seconds, does not pass it on, so two
cameras can mark each other without the marks going round for ever.

### A floodlight lit by your NVR (`light_follows`)

A camera's own detection lights its floodlight for whatever it thinks it saw, which on a
parking lot can be every car on the road. With `light_follows`, Frigate decides instead:
reostream listens to Frigate's events on the same broker and lights the camera's light
while a matching object is in view, then puts it out a while after the last one leaves.

```toml
[[camera]]
name = "pano"
# ...
light_follows = "yard"         # the NVR's camera whose detections light it
light_zones = ["driveway", "porch"]  # only in these Frigate zones; leave out for anywhere
# light_labels = ["person"]            # the default
# light_hold = 60                      # seconds after the last one leaves; the default
light_hours = "dark"                   # or "17:00-07:00"; leave out for any time
```

It needs `mqtt` under `[events]`, and Frigate publishing to that broker. If Frigate's
`topic_prefix` is not `frigate`, set `frigate_prefix` under `[events]` to match.

The camera's page has a switch for this under Lights, **Floodlight controlled by**: camera
or NVR, with the NVR's camera, what it sees, zones (Frigate), hold and hours. Picking one
saves nothing until **Save**. It writes these lines and sets
the camera's own trigger together: off for Frigate, on motion for the camera, so the two
never both drive it. Handing it back to the camera keeps the lines with
`light_control = "camera"`, ready to switch back. Editing the file by hand instead, set the
camera's own light to off on its page, or both will drive it. An object Frigate
calls stationary (a parked car) does not keep the light on, and reostream only puts out a
light it lit, so one switched on from the page or Home Assistant stays on.

`light_hours = "dark"` lights it only while the camera's own light sensor has it in night
mode, the moment it switches to black and white and its infrared comes on, the way the
camera's own trigger works. The camera says so on the connection reostream already holds
for its alerts, and the log shows each switch ("pano: the camera says night"). Leave the
camera's day and night setting on Auto. Once lit, the light stays on until the person has
gone, even if the camera calls its lit picture day.

A time window such as `"17:00-07:00"` is on reostream's own clock. In Docker that is UTC
unless the container has `TZ` set, for example `-e TZ=America/Chicago`.

### Your own sound on detection (`sound_follows`, `sound_by`)

A camera with a speaker can play a clip of your own when Frigate sees someone, instead of
its siren on its own detection. reostream plays the clip over two-way talk, so it is not held
to the siren's 10 seconds or to the one sound the camera stores.

On the camera's Audio page, upload the clip under **Clip** (any audio file, up to 30
seconds) and try it with **Play on camera**. Then under **Sound on detection** choose
NVR, with the NVR's camera, what it sees, zones (Frigate) and hours; that writes these lines and turns the
camera's own siren on detection off:

```toml
[[camera]]
name = "pano"
# ...
sound_follows = "yard"  # the NVR's camera whose detections play it
sound_zones = ["driveway"]   # leave out for anywhere
# sound_labels = ["person"]     # the default
# sound_cooldown = 60           # least seconds between two plays; the default
sound_hours = "dark"            # or "17:00-07:00"; leave out for any time
```

It plays once for each person Frigate tracks, not again while they stay, and no sooner than
the cooldown after the last play. It is not played over someone talking through the
camera. The clip is kept beside the config, in `sounds/<camera>.pcm`. Choosing Siren again
hands it back to the camera's siren and keeps the lines with `sound_control = "camera"`.

**Several clips.** Every clip under **Saved clips** (the quick replies) can be played too.
Tick the ones to play under Sound on detection, and pick what happens with several: the
next one each time, one at random, or all of them one after another.

**Playing on.** A clip always plays to its end, whatever the detection does. **Keep playing**
plays on, clip after clip, while what was seen is still there and for that many seconds after
it leaves, up to 10 minutes in all.

**The camera's own detection.** Choose **camera clips** and the camera's own person,
vehicle, animal or package detection plays them, with no NVR or MQTT broker needed. There
are no zones that way; hours, the cooldown and the clip choices all apply.

```toml
sound_by = "camera"                    # leave out to follow the NVR
sound_clips = ["(clip)", "Go away"]    # "(clip)" is the one under Clip; leave out for it alone
sound_order = "random"                 # "rotate" (the default), "random" or "all"
sound_after = 30                       # keep playing until 30 s after they leave; 0 plays once
```

### Quick replies and the doorbell's auto reply

On a doorbell, the Audio page keeps **Quick replies**: named clips of up to 30
seconds ("Be right there", "Leave it at the door"). Each one is a button beside Talk on the
Live tab, played through the speaker at a press. They are kept by reostream, beside the
config in `sounds/<camera>/replies/`, so a camera's own storage is not involved. A camera
counts as a doorbell when it says so (its support block's doorbellVersion), once it has been
pressed, or when it already has an auto reply set.

**Doorbell auto reply** plays one of them when the doorbell button is pressed and nobody
talks back within the wait: from the page, the RTSP back channel or the Home app all count
as answering. It is off until a reply is chosen, and sets these lines:

```toml
[[camera]]
name = "doorbell"
# ...
reply_on_press = "Be right there"
reply_wait = 10   # seconds; 0 plays it at once
```

### Webhooks

Under Settings > Integrations > Webhooks, one URL per line. Every camera event is POSTed to
each as JSON, the same body as the MQTT `event` topic:

```json
{"camera": "front_door", "kind": "person", "on": true, "time": "2026-12-08T18:02:03-06:00"}
```

Only starts are sent unless **Also send when each one ends** is ticked, and **Only these
kinds** narrows it (person, vehicle, animal, visitor, motion). In the file:

```toml
[events]
webhooks = ["http://192.168.1.10:5678/webhook/cameras"]
webhook_kinds = ["person", "visitor"]
# webhook_ends = true
```

A Discord webhook (`https://discord.com/api/webhooks/...`) is sent a line of text in Discord's
own shape instead ("front_door: person at 18:02:03"), since Discord refuses the JSON above.
So is ntfy: `https://ntfy.sh/<topic>`, or your own ntfy server written as
`ntfy+http://192.168.1.5/<topic>`.

## Frigate PTZ and autotracking (ONVIF)

reostream can answer Frigate's PTZ requests itself and pass them to the camera over the
same connection it streams on. That covers cameras whose own ONVIF can't: battery cameras,
which have none, cameras behind an NVR or Home Hub, and autotracking, which Reolink's own
ONVIF doesn't support.

It is off until you turn it on. Add an `[onvif]` section to the config and restart:

```toml
[rtsp]
username = "frigate"
password = "$RTSP_PASSWORD"

[onvif]
# listen = "0.0.0.0:8563"
```

Frigate logs in with the `[rtsp]` username and password. Without them, `[onvif]` refuses to
start unless you set `allow_no_password = true` under it, since anyone who can reach the
port can move the cameras and change their presets. It also needs the control page
running. In Docker, publish the port too (`-p 8563:8563`).

With `allow_no_password = true` and no `[rtsp]` login, reostream takes any login, but
Frigate still needs a `user` and `password` in its `onvif` block. Without them Frigate's
ONVIF library fails before it asks reostream anything, with `bad argument type:
NoneType(None)`. Any values work, for example `user: frigate` and `password: frigate`.

Then, for each PTZ camera in Frigate's config:

```yaml
cameras:
  back_yard:
    onvif:
      host: 192.168.1.20   # reostream
      port: 8563
      user: frigate
      password: "{FRIGATE_RTSP_PASSWORD}"
      profile: back_yard   # the camera's name in reostream
```

`profile` is how Frigate picks the camera among reostream's PTZ cameras; it needs Frigate
0.18 or later. Frigate 0.17 has no `profile` and always takes the first PTZ camera, so on
0.17 this works for one PTZ camera only.

The camera's PTZ tab shows this block filled in. Restart Frigate after reostream has
first seen a camera: Frigate reads the PTZ details and presets only when it starts.
reostream reads a wired camera's when it starts; a battery camera's only when something
wakes it, so open its Live tab and use Show presets once. After that they are kept, and
Frigate never wakes the camera just to list them.

- **Every Reolink PTZ** gets Frigate's arrows, zoom and presets, including battery cameras
  (each move wakes the camera) and cameras behind an NVR or Home Hub.
- **Autotracking** works on cameras that can center on a box: the RLC-823A 16X, RLC-823S1,
  RLC-823S1W, RLC-823S2, P840, P850 and W840, wired and added by their own address. Add
  `autotracking` to the `onvif` block as Frigate's docs describe; `zooming: absolute` and
  `calibrate_on_startup: true` are a good start. Other cameras show the arrows only, on
  purpose: tracking with them would be jumpy. A TrackMix tracks by itself, which you can
  turn on under its PTZ tab.

## Apple Home (HomeKit)

reostream can put the cameras in Apple's Home app itself, with no Homebridge or go2rtc in
between. Turn it on under Settings > Integrations > HomeKit, or in the config:

```toml
[homekit]
name = "reostream"   # the bridge's name in the Home app
# port = 51827       # TCP; the default
# pin = "123-45-678" # the setup code; reostream makes one if this is not set
```

The cameras appear as one bridge, so the Home app pairs once for all of them. Settings >
HomeKit shows a QR code: in the Home app, tap **+**, then **Add Accessory**, and scan it.
Or tap **More options**, choose the bridge, and type the code shown beside the QR code. The
Home app warns that the bridge is not certified; choose **Add Anyway**. Anyone you share
the home with sees the cameras too.

Each camera has:

- live video and sound from its sub stream (its main stream if it runs no sub). The
  video is passed through as the camera sends it: the Home app asks for a size and
  bitrate, and the sub stream goes as it is, which is what a phone screen needs and stays
  smooth when you watch from away through a home hub. For a sharper picture, tick the
  camera's **main stream** box under **Cameras** on Settings > Integrations > HomeKit (`homekit_main = true` in its
  `[[camera]]` block) and it sends its main stream instead, at several times the bitrate;
  an H.265 main stream still falls back to the sub stream. The sound is turned into Opus,
  which HomeKit needs, inside reostream.
- the tile's picture, the camera's own snapshot.
- a doorbell, for a Reolink doorbell: a press rings in the Home app, with a notification
  carrying the camera's picture and a chime on HomePods. Nothing says which cameras are
  doorbells until one is pressed, so the first press makes it one, and the log asks you
  to remove the bridge in the Home app and add it again; every press after that rings.
- talk: hold the microphone button in the Home app's full-screen view, and your voice
  comes out of the camera's speaker, as with the page's Talk button. Only cameras that
  report a speaker get the button; one not heard from yet has it until it connects, and if
  the Home app still shows it on a camera without a speaker, remove the bridge in the Home
  app and add it again. While anyone
  talks through the camera, the Home app fades the camera's sound out, so you do not hear
  yourself come back from its microphone, and fades it back in about a second after your
  last word. The streams a recorder reads keep both sides.
- a motion sensor, on while the camera reports motion or any object (person, vehicle,
  animal). It is on the camera itself, so the Home app's motion notifications carry the
  camera's picture: turn them on in the camera's settings in the Home app. A wired camera
  feeds it with its own alerts, on its own address or through its NVR, no MQTT needed; a
  battery camera behind a Home Hub gets one only with a `motion_topic`.

Limits:

- **Same network.** Phones find the bridge over mDNS, which does not cross routers or
  Docker's bridge network. Run reostream with host networking (the Home Assistant app
  already does). A firewall on the host has to let in TCP 51827 and mDNS (UDP 5353).
- **Away from home** needs a Home hub (an Apple TV or HomePod) in the home, as for any
  HomeKit camera.
- **H.264 only.** HomeKit plays nothing else. A camera whose sub stream is H.265 sends its
  main stream instead, when that one is H.264. With both H.265, live view ends at once,
  with the reason in the log; set its sub stream to H.264 in the camera's Encoding
  settings.
- **Sound and talk** need the bridge added after v0.2.14. A Home app that added the
  cameras under v0.2.14 keeps the setup it saw then: no talk button, and it asks for a kind
  of sound reostream does not make, which the log says. Remove the bridge in the Home app
  and add it again (Settings > Integrations > HomeKit shows the code).
- **No recording** to iCloud (HomeKit Secure Video).
- **Battery cameras are left out,** so the Home app never wakes them.
- **A camera you leave out:** untick it under **Cameras** on Settings > Integrations > HomeKit,
  or set `homekit_off = true` in its `[[camera]]` block. The others stay paired; the Home
  app drops that camera's tile, and ticking it again brings it back.
- **Battery cameras behind a Home Hub** have video and pictures, but no motion sensor
  unless they have a `motion_topic`: reostream does not hold the hub open for them.

Pairing keys and pairings are kept in `homekit/` beside `config.toml`; keep it with the
rest of the data directory, or the Home app has to pair again.

### Starting over

**Reset pairing** under Settings > Integrations > HomeKit forgets every paired Home app and gives the
bridge a new identity. Use it when the home was deleted, or the bridge shows **No
Response** and will not come back. Remove the old bridge in the Home app (its settings,
**Remove Bridge**), then add it again with the same code. Rooms and names are set up again
there.

## Battery cameras

A battery camera (Argus and similar) keeps its TCP ports closed and is reached over UDP by
its UID. The setup page finds it by its UDP search. Added without streams, it sleeps:

```toml
[[camera]]
name = "backyard"
address = "192.0.2.20"
uid = "95270000XXXXXXXX"
password = "$BACKYARD_PW"
```

- Its sub and main streams run only while someone signed in to the control page is
  watching: Play on its tile, or its Live tab. They stop 10 seconds after the last viewer
  leaves, and after 5 minutes whatever happens.
- The streaming port and RTSP refuse its streams, so a recorder cannot hold it awake.
- Its tile shows the last picture from the last time it was awake, and its battery level,
  read from the UDP search without waking it.
- Motion: live, with nothing to set up. When the camera wakes for motion, reostream wakes
  its stream within about a second, so the presence stream carries the motion live, and
  reports it (`reostream/<camera>/motion` on MQTT). See [Motion](#motion) below.
- What it saw: once the camera has saved its clip of the motion to its card, reostream reads
  the clip's tags and sends them as `person`, `vehicle` or `animal` (and to Frigate as its
  labels), about half a minute after the motion. That is one short session with the
  camera just after it finishes recording. A camera with no card sends motion only.
- Its streams stay on demand whatever `streams` lists. Only `always_on` (below) keeps it
  awake, and only on one with constant power.

### Adding one the search does not find

The setup page's battery camera search only reaches the local network. For a battery camera
on another VLAN, use **Add a battery camera by its UID** on the setup page with its address
and UID. The UID is on the camera's sticker and in the Reolink app under the camera's info.
reostream logs in once to check the password, which wakes the camera for a moment, and adds
it with no streams so it can sleep. Battery cameras need host networking, or a fixed
`REOSTREAM_BATTERY_UDP_PORT` as described under [Mac](#mac).

### Battery cameras in Frigate

`rtsp://host:8561/<camera>` is a battery camera's presence stream: its last picture once a
second, each motion clip played in as it arrives, and live video while someone watches it
on the control page or while the camera sees motion. Its sound is the camera's own while
it is awake, a clip's while one plays, and silence otherwise. It never wakes the camera, so a
recorder can hold it open around the clock. Point Frigate at it with detection off, and add `-fpsprobesize 0` to the input:
at one frame a second, ffmpeg otherwise spends 20 seconds measuring the frame rate before
it outputs anything, Frigate gives up at 20 seconds, and the camera never records.

```yaml
go2rtc:
  streams:
    backyard: rtsp://<reostream-IP>:8561/backyard
cameras:
  backyard:
    ffmpeg:
      inputs:
        - path: rtsp://127.0.0.1:8554/backyard
          input_args: -rtsp_transport tcp -timeout 10000000 -fpsprobesize 0
          roles: [detect, record]
    detect:
      enabled: false
    record:
      continuous:
        days: 7
```

#### Motion

Live motion works with nothing to set up. reostream searches the camera once a second, which
the camera answers without waking. Asleep, it answers slowly, at its Wi-Fi's power-save pace
(about 20 to 500 ms). When its motion sensor wakes it to record, it answers within a few ms
for as long as it records, and reostream takes three such answers in a row as motion, 5 to
7 seconds after the motion starts. It then:

- wakes the stream for 30 seconds, so the presence stream, and Frigate recording it, carries
  the motion live instead of the last picture
- reports it like a wired camera's alerts: `<prefix>/<camera>/motion` on MQTT, and a Frigate
  event with `frigate_motion = true` (both need an `[events]` section)

The camera only needs motion recording on, as it is out of the box. reostream has to be on
the camera's local network: from further away (a VPN, another site) the answers are never
that fast, motion is missed, and the log says so after 10 minutes. Opening the camera in the
Reolink app, or another reostream showing it, is not motion: reostream logs that another
client connected. Its own sessions (a viewer, the camera page) are not motion either. Motion
that happens while any client is connected cannot be seen this way.

Some cameras' sensors wake them far more often than anything happens: wind in a field, the
sun on a hot surface. The camera then records nothing, but each wake used to keep it awake
for us for 30 seconds more. So after 3 wakes in 10 minutes reostream stops waking the stream
for motion for 15 minutes, longer (up to an hour) if the wakes go on straight after, and logs
when it stops and starts again. The camera's own recording carries on either way. To stop
watching a camera's wakes for good, add `motion_wake = false` to it; motion from
`motion_topic` still works.

To keep the clips themselves, turn on **Auto-save motion clips** on the camera's page. The
camera then uploads each motion clip to reostream, which saves it on your disk and plays it
into the presence stream. A clip arrives some seconds after the motion starts, once the
camera has finished recording it.

#### Always on (constant power only)

A battery camera on constant power (a plug-in adapter, not solar) can stream around the
clock like a wired camera. Tick **on a power adapter: stream all the time** in its Power row
on Settings > Cameras, or add `always_on = true` to it: reostream keeps it awake with nobody
watching and no 5-minute limit. Its streams are then served like a wired camera's: every
stream in its `rtsp` list over RTSP (`/backyard`, `/backyard_sub`) and its `.ts` links, so
Frigate can record main and detect on sub.

```toml
[[camera]]
name = "backyard"
uid = "9527000N031XXXXX"
always_on = true
streams = ["main", "sub"]
rtsp = ["main", "sub"]
```

Off by default. On a battery, even with solar, it drains the camera in days.

#### Waking it from Home Assistant (`wake_on_rtsp`)

The presence stream never wakes the camera, so a dashboard showing it through go2rtc shows
the last picture. Add `wake_on_rtsp = true` and a reader of the presence stream wakes the
camera like a viewer on the control page: go2rtc opens the stream only while someone is
looking, so the camera wakes when the dashboard shows it and sleeps 10 seconds after it
closes. The last picture shows right away while the camera wakes. The 5-minute limit still
applies; a reader still there wakes it again.

```toml
[[camera]]
name = "backyard"
uid = "9527000N031XXXXX"
wake_on_rtsp = true
```

Not with a recorder reading the stream around the clock (Frigate recording it, for one):
the camera would never sleep.

### Battery cameras behind a Home Hub or NVR

A battery camera paired to a Reolink Home Hub or NVR is reached as a channel of the hub,
with the hub's address and no UID, so reostream cannot tell it from a wired camera. Mark it
`battery = true`, or tick **Battery: sleeps until watched** for it under Settings > Camera
list. Without it, every stream it lists is held open through the hub around the clock and
the hub keeps the camera awake, which drains it in days.

```toml
[[camera]]
name = "doorbell"
address = "192.0.2.30"   # the Home Hub
channel = 1
battery = true
rtsp = ["main"]
```

It then behaves like a battery camera with a UID: on demand, the presence stream over
RTSP, `always_on` and `wake_on_rtsp` if wanted. Two differences: live motion from the
camera's search does not reach it through the hub, so its motion comes from a
`motion_topic`, and its battery level is not read.

#### A battery camera that will not add

A battery camera bound to a Reolink cloud account can refuse to add, even with the right
UID and a password just set in the app. Factory reset it, set it up again in the app as a
local camera, not under a cloud account, give it a password, and add it to reostream
again.

