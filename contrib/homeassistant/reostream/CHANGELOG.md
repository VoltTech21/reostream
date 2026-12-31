# Changelog

Each version of the add-on is the reostream release of the same version. The full notes
for every release are at <https://github.com/VoltTech21/reostream/releases>.

## 0.2.23

Home Assistant gets pan, tilt, zoom and preset controls for pan/tilt cameras, and each camera
has a still image on the streaming port. A camera can be left out of the Home app. Sound on
detection can play several clips, keep playing while something is there, or follow the
camera's own detection, and there's an Intercom page, Modes, and schedule copy. Settings on a
camera that allows one connection now work, and a config value can start with "$" by writing
"$$".

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.23>

## 0.2.22

Frigate can move PTZ cameras and autotrack through reostream over ONVIF, including battery
cameras and cameras behind an NVR or Home Hub. A floodlight can light, or a sound play, on
your NVR's detections: Frigate, Blue Iris, Home Assistant or any MQTT topic. Doorbells get
quick replies and an auto reply, every camera behind an NVR or Home Hub now sends alerts,
and events can go to webhooks. Talk from the page is a session you start and end, and its
recording lasts exactly that long. The add-on also reads the ingress header Home Assistant
2027.12 keeps.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.22>

## 0.2.21

The floodlight button, Home Assistant's floodlight and each camera's health now follow
what the camera is doing, without a refresh. Talk from the page works in Firefox ESR and
sounds the same in every browser. A battery camera kept always on serves its main and sub
streams to Frigate like a wired camera. Talk recordings can be deleted, the Logs page can
show US dates, and a note after each update lists what is new.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.21>

## 0.2.20

A battery camera on a power adapter can be kept streaming around the clock with a switch
on the Cameras settings page. Talk from the page stays connected while you are on it, and
Save talk now keeps a whole conversation in one clip. Apple Home shows the talk button only
on cameras that have a speaker.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.20>

## 0.2.19

Two-way talk now works for cameras behind an NVR or Home Hub: the talk button shows up
for cameras with a speaker, and the sound comes out of the camera. During talk, the live
sound stays silenced until the speaker's echo has died away in the room, rather than for a
fixed time, so less of it gets through in an echoey room.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.19>

## 0.2.18

Talking through a camera no longer brings your own voice back in Frigate's live view when
go2rtc takes the camera's sound from `<camera>_opus`: you still hear the person at the
camera between your sentences, and recordings keep both sides. Talk from Frigate now
reaches the camera as wideband Opus instead of telephone-quality G.711, so voices are
clearer. In Apple Home you now hear the visitor while you talk.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.18>

## 0.2.17

Each camera's sound is available as Opus at `<camera>_opus` for go2rtc's WebRTC, so
Frigate's live view no longer needs an ffmpeg per camera for sound. Apple Home can show a
camera's main stream for a sharper live view. Stream links on the page now use the Home
Assistant host's address instead of a proxy or Nabu Casa domain, which only forwards Home
Assistant itself. A dual-lens camera's zoom_sub behind an NVR no longer goes dark after
the NVR pauses its channel.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.17>

## 0.2.16

Talking through a camera no longer brings your own voice back in Apple Home or on
reostream's page, and long talks no longer stall after about 8 seconds. The log starts
with reostream's version.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.16>

## 0.2.15

Apple Home (HomeKit) gets the camera's sound and the talk button, and Reolink doorbells ring
in the Home app. If you added the bridge under 0.2.14, remove it in the Home app and add it
again to get sound and talk.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.15>

## 0.2.14

The cameras can show in Apple's Home app, with live video, pictures and motion sensors:
turn it on under Settings > HomeKit. A camera that allows one connection runs all its
streams over it. Talk can be saved to Recordings. Behind an NVR, a dual-lens camera's
`zoom_sub` asks for the second lens's Fluent stream.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.14>

## 0.2.13

Battery cameras report person, vehicle and animal from the clip they save to their card,
after the motion. Recordings play from 0.25x to 16x. Claiming the install signs you in. A
camera behind an NVR that comes back after going dark no longer stays dark until a restart.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.13>

## 0.2.12

Live view in the page plays closer to live. A camera that allows only one connection can be
added from the page with its main stream.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.12>

## 0.2.11

reostream shows under Settings > Updates when a new release is out (with the cameras added
to Home Assistant). Saved PTZ views can be deleted from the Live tab. Fixes: an always-on
camera reached by UID has its own sound on RTSP again, controls with an undo no longer
disappear after a save, and the detection zone editor keeps working while a brush is picked.
Clips are no longer included in Home Assistant backups.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.11>

## 0.2.10

Lighter on CPU and memory. Battery cameras behind a Home Hub or NVR sleep until watched.
Talk offers G.711 first again. A fix for an NVR's sub stream serving the main one after a
reconnect, and a guard against a battery camera waking for motion over and over.

Notes: <https://github.com/VoltTech21/reostream/releases/tag/v0.2.10>
