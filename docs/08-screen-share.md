# 8. Screen Sharing

This document describes the design of screen sharing in SquadVoice: goals, data flow, quality control, wire messages, relay rules, loss repair, capture and codec, security, UI, settings, and tests. It assumes you know the voice design in [01-architecture.md](01-architecture.md) and the wire rules in [02-protocol.md](02-protocol.md). Security background is in [07-security.md](07-security.md).

## 8.1 Goals and non-goals

### Goals

- Screen sharing is a secondary feature. It must be present but unobtrusive.
- Voice always has priority. Video never delays voice.
- Sharing must not hurt the game. Capture and conversion run on the GPU. A hardware encoder is used when present. All video is paced, so bursts never queue in front of voice.
- The feature works on weak or unstable home internet. The bitrate, frame rate, and resolution adapt. Lost packets are repaired. Viewers can ask for a keyframe.
- Viewers opt in. Nothing is decoded unless the user chooses to watch.
- Everything runs inside the existing Noise and AES-GCM session. The host decides who may share.
- The feature is wire-compatible with v1.0 and v1.1. Old peers ignore the new payload types.

### Non-goals

- Sound that is not asked for. Sound is an option (off by default), described in 8.12.
- Echo cancellation of the share sound, or end-to-end encryption of it (it rides the same session as voice).
- Simulcast, or a different quality for each viewer.
- 60 fps.
- Remote control of the shared screen.
- Recording.

## 8.2 Overview

A sharer captures a window or a monitor. The frames are converted and encoded on the sharer's PC. The encoded video is split into packets and sent to the host. The host relays the packets to each viewer. Each viewer rebuilds the frames and decodes them.

```
SHARER
  Capture (Windows.Graphics.Capture)
     |  GPU texture
     v
  GPU convert and scale to NV12 (D3D11 video processor)
     |
     v
  H.264 encoder (hardware MFT, or software fallback)
     |  Annex-B access units
     v
  Packetizer (fragments <= 1100 bytes, seq, send history ring)
     |
     v
  Client pacer (own goroutine, drains at max(1.5 x target, 500 kbps))
     |  VideoC2S, inside the existing AEAD session
     v
HOST (server relay)
  Uplink: seq gap detection, uplink NACKs
  Cache: last 1024 VideoS2C packets per stream
     |
     v
  Video pacer (one queue per viewer)
     |  VideoS2C, sealed at send time
     v
VIEWER (one assembler per watched stream)
  Assembler (dedupe, reorder, NACK, keyframe chain)
     |  complete access units only
     v
  Decoder (Microsoft H.264 decoder MFT, NV12 output)
     |
     v
  NV12 to RGBA, scaled to the window
     |
     v
  Viewer window
```

Voice does not use any of the video queues. It keeps its own immediate path through the server and the client. See 8.3 for why.

## 8.3 Quality levels and adaptation

### Quality presets

The user picks a quality preset. Each preset sets a bitrate cap and a ladder of resolution and frame rate steps.

| Preset | Bitrate cap (kbps) | Ladder (rung: minimum target kbps) |
|--------|--------------------|-------------------------------------|
| High | 4000 | 1080p30: 2500; 720p30: 1200; 720p15: 600; 540p15: 350; below that: 360p10 |
| Medium | 2000 | 720p30: 1200; 720p15: 600; 540p15: 350; below that: 360p10 |
| Low | 1000 | 720p15: 600; 540p15: 350; below that: 360p10 |
| Auto | 4000 (High ladder) | Uses the High ladder. Starts at 1500 kbps |

Resolution values are heights. The width follows the source aspect ratio. Dimensions are even. The share never scales above the source size.

### Rate control

The sharer's rate controller runs every 500 ms. Its inputs are:

- worst loss (%),
- round-trip time (ms),
- budget (kbps, from the host upload limit),
- pacer queue delay (ms).

It keeps a baseline RTT, which is the minimum RTT over the last 30 s. It compares each RTT with this baseline.

| Condition | Action |
|-----------|--------|
| Severe: loss 10% or more, or RTT above baseline by more than 100 ms, or queue above 200 ms | Target x 0.7, at most once per second. No increase for 3 s |
| Mild: loss 3% to 10%, or RTT above baseline by more than 50 ms | Target x 0.9, at most once per second |
| Good: loss below 2%, RTT above baseline by less than 40 ms, and queue below 50 ms, for at least 1 s | Target + the larger of 8% or 50 kbps, per second |

The target is always kept between 250 kbps and the lower of the preset cap and the budget (when the budget is set). The target starts at the lower of the cap and 1500 kbps.

### Ladder changes

- The ladder step (resolution and frame rate) is chosen from the target. The choice uses hysteresis, so the step does not flap.
- A resolution change restarts the encoder. It starts a new stream epoch and a keyframe. A resolution change happens at most every 10 s when it goes up and at most every 2 s when it goes down. A promotion is checked again against the current target when it is due. The only exception is a change of the captured source's own size, which restarts the encoder at once.
- A frame rate change can happen at any time.

### Why voice keeps priority

- Voice and video use separate paths in both the client and the server.
- The client pacer runs in its own goroutine. Voice and ping are never queued behind video.
- The server voice path is immediate. It never waits for the video pacer.
- The video pacer drains each viewer at a limited rate. Its queues are bounded (see 8.5).
- On the sharer's PC, the share threads run below normal priority. The encoder feeding thread runs at normal priority. Voice threads keep ABOVE_NORMAL priority.
- The rate controller reads the pacer queue delay. A growing queue lowers the target before the queue can get large.

### Bandwidth

Host upload for one stream is the viewer count multiplied by the per-viewer bitrate. The bitrate never goes above the preset cap. It also never goes above the budget, which is the host upload limit divided by the viewer count.

Host upload at the cap, per stream (values are the ceiling, not measurements; packet overhead is not included):

| Viewers | High (4000 kbps cap) | Medium (2000 kbps cap) | Low (1000 kbps cap) |
|---------|----------------------|------------------------|---------------------|
| 1 | 4.0 Mbit/s | 2.0 Mbit/s | 1.0 Mbit/s |
| 2 | 8.0 Mbit/s | 4.0 Mbit/s | 2.0 Mbit/s |
| 3 | 12.0 Mbit/s | 6.0 Mbit/s | 3.0 Mbit/s |
| 4 | 16.0 Mbit/s | 8.0 Mbit/s | 4.0 Mbit/s |

The host can set an upload limit (Auto, 3, 6, 10, or 20 Mbps). With a 10 Mbps limit and 4 viewers, the budget is 2.5 Mbit/s per viewer. The sharer then lowers its target to fit.

## 8.4 Protocol additions

The new payload types are carried inside Data (0x10) messages, like the existing payload types in [02-protocol.md](02-protocol.md) section 2.9.2. All multi-byte fields are big endian. The sizes below are exact, or minimum where noted.

### Message types

| Value | Name | Direction | Exact or minimum size |
|-------|------|-----------|-----------------------|
| 0x09 | Caps | server to client | exact 6 |
| 0x0A | ShareState | client to server | exact 9 |
| 0x0B | Watch | client to server | exact 3 |
| 0x0C | VideoC2S | client to server | minimum 15, plus at least 1 data byte |
| 0x0D | VideoS2C | server to client | minimum 16, plus at least 1 data byte |
| 0x0E | ViewerFeedback | client to server | 8 + 2 x n |
| 0x0F | SharerFeedback | server to client | 8 + 2 x n |
| 0x10 | ShareAudioC2S | client to server | minimum 9, plus at least 1 Opus byte (see 8.12) |
| 0x11 | ShareAudioS2C | server to client | minimum 10, plus at least 1 Opus byte (see 8.12) |

### Roster flags

Four bits are added to the roster flags in [02-protocol.md](02-protocol.md) section 2.9.2.

| Bit | Flag | Meaning |
|-----|------|---------|
| 4 | FlagSharing | The user is sharing |
| 5 | FlagSharePaused | The share is paused |
| 6 | FlagWatching | The user is watching at least one stream |
| 7 | FlagShareAudio | The user's share carries sound |

Older clients ignore these bits.

### Caps (0x09)

Server to client. Sent to an admitted user after every roster send to that user. Also sent at once when that user's share permission or state changes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x09` |
| caps | 4 (u32) | Bit 0 `CapScreenShare`: the server supports screen sharing. Bit 1 `CapMayShare`: this user may start sharing now |
| shareReason | 1 (u8) | `0` ok, `1` not allowed by host policy, `2` room busy (maximum sharers already), `3` stopped by host (sticky until the user stops and starts again), `4` server-muted |

A client that never receives Caps must treat screen share as unsupported. This is the case for an old server.

### ShareState (0x0A)

Client to server. Sent every 1 s while sharing, and at once on any change. When sharing stops, it is sent 3 times with `flags = 0`.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0A` |
| flags | 1 (u8) | Bit 0 active. Bit 1 paused. Bit 2 the share carries sound (8.12) |
| stream | 1 (u8) | Stream epoch, chosen by the sharer. Incremented (mod 256) on every new share start and every encoder restart (resolution change). Video for other epochs is dropped |
| width | 2 (u16) | Current encoded width. Even, 16 to 1920 |
| height | 2 (u16) | Current encoded height. Even, 16 to 1088 |
| fps | 1 (u8) | Current target frame rate, 1 to 30 |
| quality | 1 (u8) | `0` auto, `1` low, `2` medium, `3` high. Informative only |

Server rules:

- Accepted only from admitted users who are not server-muted.
- If the user may not share (policy, busy, or stopped by host), the server ignores the state and sends Caps with the reason.
- A share expires 3 s after the last active ShareState.
- At most 2 sharers at a time.
- Width, height, or fps outside the bounds are ignored.

### Watch (0x0B)

Client to server. Sent every 1 s while watching.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0B` |
| sharer uid | 1 (u8) | The user being watched |
| on | 1 (u8) | `1` watch, `0` stop |

The server expires a watch 3 s after its last refresh. Watching yourself, or a user who is not sharing, is ignored. When a new watcher appears for a stream, the server asks the sharer for a keyframe. That request is rate-limited (see 8.5).

### VideoC2S (0x0C)

Client to server. One fragment of one encoded access unit.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0C` |
| stream | 1 (u8) | Stream epoch |
| seq | 2 (u16) | Per-stream packet sequence number. Wraps |
| frame | 2 (u16) | Per-stream frame number. Wraps |
| frag | 2 (u16) | Index of this fragment in the frame |
| frags | 2 (u16) | Number of fragments in the frame. 1 to 1024. `frag < frags` |
| flags | 1 (u8) | Bit 0 keyframe (set on every fragment of an IDR frame). Bit 1 retransmit |
| ts | 4 (u32) | Sharer capture time in ms (mod 2^32). Used for playout and latency statistics |
| data | 1 to 1100 | Annex-B H.264 access unit bytes |

### VideoS2C (0x0D)

Server to client. Same as VideoC2S, with one extra field after the message type. The server sets the sharer uid from the session. It never takes the value from the client. The header is 16 bytes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0D` |
| sharer uid | 1 (u8) | Set by the server from the session |
| stream through data | as VideoC2S | Same layout as VideoC2S |

The largest VideoS2C payload is 16 + 1100 = 1116 bytes. This fits the 1175-byte plaintext limit in [02-protocol.md](02-protocol.md) section 2.9.1.

### ViewerFeedback (0x0E)

Client to server. Sent every 500 ms while watching. Also sent at once when there are new NACKs or a keyframe request, but no more often than every 20 ms (at most 50 per second).

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0E` |
| sharer uid | 1 (u8) | The sharer of the stream |
| stream | 1 (u8) | Stream epoch |
| flags | 1 (u8) | Bit 0 keyframe request |
| loss | 1 (u8) | Percent of this stream's packets lost before repair, over the last 2 s. `255` = unknown |
| recvKbps | 2 (u16) | Received video rate |
| n | 1 (u8) | Number of NACKed seqs. At most 64 |
| seq | 2 (u16) x n | NACKed sequence numbers |

### SharerFeedback (0x0F)

Server to client. Sent every 500 ms to an active sharer. Also sent at once for keyframe requests or NACKs.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0F` |
| stream | 1 (u8) | Stream epoch |
| flags | 1 (u8) | Bit 0 send a keyframe now |
| viewers | 1 (u8) | Current watcher count |
| worstLoss | 1 (u8) | The larger of the server-measured uplink loss on this stream and all viewers' reported loss. `255` = unknown |
| budgetKbps | 2 (u16) | Highest bitrate the host can relay to all viewers (host upload limit divided by viewers). `0` = no limit |
| n | 1 (u8) | Number of uplink NACKs. At most 64 |
| seq | 2 (u16) x n | Sequence numbers the server never got from the sharer |

### Compatibility

| Pair | Result |
|------|--------|
| New client, old server (v1.0 or v1.1) | The server ignores the new types. No Caps arrives, so the client treats screen share as unsupported and shows it dimmed. Voice works as before |
| Old client, new server | The old client ignores Caps, the video types, and the new roster bits. Voice works as before |
| Share with sound, old viewer or old server | The sound packets and bit 2 of the ShareState flags and bit 7 of the roster flags are unknown and ignored. The picture is unaffected. The ShareState keeps its exact length of 9, which old servers require |
| New client, new server | Full feature |

Old peers ignore payload types they do not know. The voice path does not change.

## 8.5 Relay behaviour

This section covers the server (in `internal/server`). The host's own client is a normal session that connects over loopback. It has no special case.

### Share state and policy

The server keeps per-session share state: active, paused, stream, width, height, fps, time of the last state, and whether the host stopped the share.

Sharing policy is one of three values. The default is `everyone`.

- `everyone`: any admitted, non-muted user may share.
- `host`: only the host may share.
- `nobody`: no one may share.

The host can also do three things from the host management API. These work like the server-mute call:

- `StopShare(userID)`: ends that user's share. The user gets reason 3 until they send an inactive ShareState.
- `SetSharePolicy(p)`: changes the policy. The app stores it in the config.
- `SetShareUploadLimit(kbps)`: sets the upload limit for video. `0` means automatic, with no cap.

Roster flags reflect sharing, pause, and watching. A share start, stop, or pause is a real change, so the roster is sent at once. A watch start or stop is also a real change.

### Subscriptions

Each watch is a pair of (viewer, sharer) with a 3 s expiry. Video is forwarded only to the current watchers of that sharer. It is never sent to a user who is not watching, and never sent back to the sharer.

### Forwarding and the cache

- For each VideoC2S from an active, allowed sharer with the matching stream, the server sends a VideoS2C to each current watcher. The send goes through the video pacer.
- The server keeps a ring cache of the last 1024 VideoS2C payloads for each stream, indexed by seq. The cache stores plaintext. The memory bound is about 1.2 MB per sharer.
- A viewer's NACK is served from the cache. The resent packet has flags bit 1 set. It is sent only to that viewer.
- A NACK for a seq that is not in the cache is ignored. The uplink NACK path brings the packet back from the sharer. The server then forwards it to everyone in the normal way.

### Uplink NACK

- The server checks each stream's seq numbers for gaps.
- Missing seqs are listed in the next SharerFeedback.
- Each seq is NACKed at most 2 times. The second NACK is sent at least `max(1.5 x RTT, 40 ms)` after the first. After that the server gives up on the seq.
- The server measures uplink loss per stream over 2 s. It compares expected seqs with received seqs. This value is part of `worstLoss`.

### Keyframe requests

A keyframe is requested in three cases: a viewer sets the request flag, a new watcher appears, or the stream changes. The server forwards each request to the sharer as a SharerFeedback flag. It sends at most one per second for each stream.

### Pacer

The video pacer is one goroutine that owns one queue per viewer.

- Each viewer drains at `max(1.5 x the stream's observed input rate, 600 kbps)`.
- If an upload limit is set, the total of all video sends is also capped by that limit.
- The tick is about 2 ms. The burst per tick is at most 5 ms of data.
- Packets are sealed when they are sent, so the counter order matches the send order.
- The voice path never waits for the pacer.
- Share sound goes through a priority lane of the viewer queue (see 8.12). It leaves before any queued video in the next tick, and is not limited by the video rate or the upload limit.

### Limits

| Limit | Value |
|-------|-------|
| Maximum concurrent sharers | 2 |
| Video packets from a sharer | 1500 packets/s, burst 600. Video from a user who is not a sharer is dropped |
| Share sound packets from a sharer | 100 packets/s, burst 50. Sound from a user who is not a sharer, from a paused share, from a share that did not announce sound, or of another stream epoch is dropped |
| Priority lane per viewer queue | 64 packets; when full the oldest are dropped |
| ViewerFeedback | 50/s, burst 50. Has its own bucket |
| Retransmissions to one viewer | 300 packets/s per viewer |
| Ring cache per stream | 1024 packets (about 1.2 MB per sharer) |
| Viewer queue | 300 ms of data (never less than 256 KiB, so one keyframe always fits; the drain rate is 1.25 x the peak input rate of the last second, between 600 kbit/s and 7.5 Mbit/s) or 512 packets, whichever is reached first |
| Queue overflow | Drop the oldest queued packets of that viewer, then request a keyframe for that stream |
| Keyframe requests | At most 1 per second per stream |
| Uplink NACKs | At most 2 per seq. At most 64 seqs per SharerFeedback |
| ShareAudioC2S | Has its own bucket (not the control limiter) |
| ShareState and Watch | Use the existing control limiter (10/s, burst 20). About 1/s each |
| Share and watch expiry | 3 s after the last refresh |

The control limiter must leave room for ping, ShareState, and one Watch per watched sharer, plus other control traffic. Feedback messages must not use the control bucket.

## 8.6 Loss repair and latency

### Packetizer

The sharer's packetizer splits each access unit into fragments of at most 1100 bytes. It sets the stream, seq, frame, frag, frags, flags, and ts fields. It keeps a send history ring of the last 1024 packets. When the server sends an uplink NACK, the packetizer returns the stored packets with those seqs. Unknown seqs are ignored.

### Assembler

Each viewer has one assembler for each watched stream. It does the following.

- Accepts packets. It removes duplicates. It handles reordering and sequence wrap.
- Outputs complete frames in frame order. A frame is complete when all of its fragments have arrived.
- Decodes only from an unbroken chain that starts at the last keyframe.

### NACK timing

For each missing packet:

| Step | Timing |
|------|--------|
| First NACK | Right away when the gap is seen, after a 5 ms reorder grace |
| Second NACK | Once, after `max(1.5 x RTT, 40 ms)` |
| Give up | At `max(3 x RTT, 150 ms)`, plus a jitter allowance |


### Keyframe chain rule

- If a frame is given up because parts are still missing, the assembler discards frames until the next keyframe.
- It then raises a keyframe request. It sends at most one request every 500 ms.
- A stream epoch change resets the assembler and requests a keyframe.

This rule keeps the decoder from decoding frames that depend on missing data.

### Bounds

- At most 64 frames in flight.
- At most 4 MiB buffered.
- At most 1024 fragments in one frame.

Anything beyond these bounds is dropped.

### Keyframes from the encoder

The encoder produces a keyframe only when one is requested. It also produces one every 10 s as a safety net.

### Latency

The spec sets no target end-to-end latency. The delay comes from these parts:

- capture and conversion on the sharer,
- encoding,
- the sharer's pacer queue (kept short by the rate controller),
- the network,
- the server's video pacer,
- the viewer's repair deadlines, which hold a frame until it is complete or given up,
- decoding and conversion on the viewer.

The assembler reports a last-frame latency estimate. The sharer's ts field gives the capture time for these estimates. Use the diagnostic command in 8.11 to measure encode time, capture rate, and bitrate on a real machine.

## 8.7 Capture and codec

These packages are Windows only. They use syscalls and COM, as `internal/audio` does. They use no cgo and add no third-party dependencies. Non-Windows builds use `_other.go` stubs, so `GOOS=linux go vet ./...` still runs.

### Capture: `internal/screen`

- Capture uses Windows.Graphics.Capture (WinRT). The code gets the factory with `RoGetActivationFactory`. It creates the capture item with `IGraphicsCaptureItemInterop`, using `CreateForWindow` or `CreateForMonitor`.
- The frame pool is free-threaded (`Direct3D11CaptureFramePool.CreateFreeThreaded`). The capturer polls `TryGetNextFrame` at the target frame rate. It uses no WinRT delegates.
- The cursor is drawn when the option is on.
- The yellow capture border that WGC draws stays on. It is a security indicator.
- When the source size changes, the frame pool is recreated.
- When a window closes, the capturer reports the end of the share.
- When a window is minimized, no frames arrive. The capturer reports that the source is paused.
- Frames are GPU NV12 textures. The D3D11 video processor converts BGRA to NV12 and scales in one step. The output size comes from the source aspect ratio.

### Hybrid GPU adapter

On laptops with two GPUs (for example Intel and NVIDIA), the D3D11 device is created on the adapter that owns the captured monitor. The adapter LUID is exposed. The encoder selection uses it.

### Encoder: `internal/vcodec`

The encoder is an H.264 Media Foundation transform (MFT).

- It prefers a hardware H.264 MFT. The code enumerates with `MFTEnumEx` and `MFT_ENUM_FLAG_HARDWARE`, and matches the adapter with `MFT_ENUM_ADAPTER_LUID`.
- The hardware encoder runs in async mode. It uses the media event generator, with `METransformNeedInput` and `METransformHaveOutput`. It is unlocked with `MF_TRANSFORM_ASYNC_UNLOCK`. It gets D3D textures through `IMFDXGIDeviceManager`.
- If no hardware encoder is available, the Microsoft software encoder (`CLSID_MSH264EncoderMFT`) is used. It is synchronous. It takes CPU NV12 that is read back from a staging texture.
- Settings:
  - profile Main or Constrained Baseline,
  - no B-frames,
  - `CODECAPI_AVLowLatencyMode` set to 1,
  - CBR or low-delay VBR,
  - a small VBV buffer (about one frame to 0.5 s),
  - a very long GOP. Keyframes come only on request, plus the 10 s safety net.
- The bitrate can change while encoding (`CODECAPI_AVEncCommonMeanBitRate`).
- A keyframe can be forced (`CODECAPI_AVEncVideoForceKeyFrame`).
- Output is Annex-B. SPS and PPS are placed before every IDR frame. If they are not in the stream, they are taken from `MF_MT_MPEG_SEQUENCE_HEADER`.
- The encoder in use (hardware vendor or software) is reported to the UI.

### Decoder

- The decoder is the Microsoft H.264 decoder MFT (`CLSID_MSH264DecoderMFT`). It is synchronous. It outputs NV12 in system memory.
- It handles `MF_E_TRANSFORM_STREAM_CHANGE`. It enables `MF_LOW_LATENCY`.
- Before an access unit reaches the decoder, every SPS in it is checked. A picture above 1920 x 1088, or below 16 x 16 (coded size included), a subset SPS, and an SPS that does not parse are refused, and the access unit is counted as rejected. The decoder is not rebuilt for it. An access unit is at most 4 MiB. This limits what a hostile stream can do.
- Only access units that the assembler reports as complete are fed to the decoder.

### Conversion for the viewer window

- NV12 is converted to RGBA and scaled to the requested size.
- The conversion uses fixed-point BT.709 with limited range.
- Rows are processed in parallel. The conversion is benchmarked.

### Media Foundation lifecycle

- `MFStartup` and `MFShutdown` are reference counted. They run once for the process.
- Each thread that uses COM uses an MTA apartment, as `internal/audio` does.

### Known limitations

- **Exclusive full-screen games may capture black.** Run the game in borderless windowed mode to share it.
- **Windows N editions need the Media Feature Pack.**
- **HDR is not tone-mapped.** HDR content may look wrong on the viewer.

## 8.8 Security and privacy

- **No new keys, ports, or handshakes.** Video uses the existing AEAD session. The replay window and counters do not change. The uid is always set by the server. Clients cannot pick it.
- **The host controls who may share.** The host can change the policy, and can stop anyone's share at any time. A server-muted user cannot share.
- **Viewing is opt-in.** A viewer decodes nothing unless the user chose to watch. This limits the decoder's attack surface to explicit user actions. The Microsoft decoder is patched by the OS. The output size is bounded (see 8.7).
- **Bounds everywhere.** Fragment counts, frame bytes, frames in flight, cache sizes, NACK counts, and keyframe rates all have limits (see 8.5 and 8.6).
- **No retransmission amplification.** A viewer can make the server send at most 300 retransmitted packets per second. Those packets go only to that viewer.
- **The sharer's privacy is protected.**
  - The user picks the source explicitly, from a window list first.
  - A red indicator is shown while sharing, and a tray item is available.
  - WGC draws a yellow border around the captured source.
  - While a whole screen is shared, the app's own windows are excluded from capture (unless the user turned the option off; see 8.9).
  - Nothing starts automatically.
  - The chosen source is not saved.
- **The server never parses H.264.** It treats video as opaque bytes. It checks only the headers and bounds.
- **Metadata is still visible.** The packet sizes and timing reveal that a share is running, as with voice (see [07-security.md](07-security.md) section 7.6).

## 8.9 User interface

The UI is in Gio. It is designed to stay out of the way.

| Place | Behaviour |
|-------|-----------|
| Share control | An icon button in the room header, just left of the settings gear. Idle, it is a muted screen icon. While sharing it becomes a pill: a breathing red dot, the word `LIVE`, and an eye with the viewer count. It turns amber and reads "Paused" when paused. Dimmed when the host does not support sharing or the user is not allowed; clicking it shows the reason in a short message. Clicking the pill opens the status panel |
| Picker panel | Opens in the main window as an overlay sheet titled "Share your screen". Tabs for Windows and Screens. A 2-column grid of cards, each with a preview of a window or screen. A window with no preview shows its program icon. Previews are made locally only while the picker is open; they are never saved or sent. A quality choice (Auto, Low, Medium, High), a "Show cursor" option, and a "Start sharing" button. On the Screens tab only, there is also a "Hide SquadVoice from the share" option below "Show cursor" (sub-line: "Your SquadVoice windows stay out of the picture you share."). It is not shown on the Windows tab. Changing it is saved at once, like the other picker options. On small windows the list of sources shrinks to make room. Under the other toggles there is a "Share sound" toggle on both tabs (8.12) |
| Status panel | Shown when the share pill is clicked while sharing. Titled "Sharing your screen". Shows the source, resolution, fps, kbps, viewers, encoder and "Sound: On/Off", and buttons for Pause (Resume while paused) and Stop sharing |
| Roster | A `LIVE` chip next to a sharer. It shows `PAUSED` when paused. For other users, clicking the chip starts or stops watching; a filled chip means you are watching. A small eye icon marks users who are watching a share. A small speaker next to the LIVE chip marks a share with sound |
| Viewer window | A separate window for each watched sharer, titled "<name> — screen". Resizable. The picture is letterboxed. Moving the mouse or pressing a key shows a top bar with the name, picture information (resolution, fps, kbps), and buttons for fullscreen and close, and, when the share has sound, a speaker button (mute) and a volume slider (0 to 200%). The top bar hides after 2 s without activity. Double-click or F11 toggles fullscreen. Esc leaves fullscreen |
| Viewer states | "Waiting for picture…", "Paused", and "Stopped sharing" are shown in the centre of the window. "Poor connection" is a badge at the bottom, shown when no new picture arrives for 2 s, a keyframe is awaited for more than 1 s, or loss that repair could not fix goes on for several seconds. It appears after the condition held 1.5 s and goes away after it was clear for 2 s. The window closes 3 s after Stopped sharing |
| Tray | A "Stop sharing" menu item, shown while sharing. The tooltip ends with "Sharing screen" |
| User list (host) | In the sheet of a user who is sharing (click their row), "Stop their screen share" under "As host" ends that share |

The main window and viewer windows are excluded from capture (`WDA_EXCLUDEFROMCAPTURE`) only while all three of these hold: this user is sharing (a paused share counts), the shared source is a whole screen, and the option `shareHideApp` is on. In every other case (not sharing, sharing a single window, or the option off) the windows use `WDA_NONE`, so PrintScreen, the Snipping Tool, OBS, and Discord can capture them normally. The state is applied at once when a share starts or stops, when the source kind becomes known, when the option changes in Settings during a share, and to every viewer window that opens while sharing. The UI remembers the state applied to each window and does not apply it twice. The calls run off the UI event goroutine. On Windows versions that cannot exclude windows from capture, the windows stay visible.

## 8.10 Settings

### Config keys

| Key | Values | Default | Notes |
|-----|--------|---------|-------|
| `shareQuality` | `auto`, `low`, `medium`, `high` | `auto` | Quality preset (8.3) |
| `shareCursor` | `true`, `false` | `true` | Draw the cursor in the share |
| `shareHideApp` | `true`, `false` | `true` | Keep SquadVoice's own windows out of a share of a whole screen. Has no effect on a share of a single window. The picker shows it on the Screens tab; Settings sets the default and applies live during a share |
| `shareAudio` | `true`, `false` | `false` | A share you start carries sound (8.12). The picker and Settings show it; it is saved at once |
| `sharePolicy` | `everyone`, `host`, `nobody` | `everyone` | Who may share. Host only. Saved by the app when the host changes it |
| `shareUploadLimitKbps` | `0` or a value in kbps | `0` (auto) | Host upload limit for video. Host only |
| hotkey `share` | a key combination | unbound | Starts or stops sharing |

Unknown values are clamped to the defaults. Old config files load without change. The chosen source is never saved.

### Settings screen

- Settings is a home list with a search field, grouped into Voice, Sharing, and App. There are no tabs; Ctrl+Tab is not used. Each setting is a page of its own; Esc clears a search, then goes back.
- The Screen share page has a "Quality" group and an "In your share" group with the cursor option, the "Hide SquadVoice from the share" option (the default for the picker), and the "Share sound" option (8.12).
- The host also sees a "Room rules" group on the Hosting page (while hosting), with "Who can share screen" (labels Everyone, Only me, and Nobody, for the values `everyone`, `host`, and `nobody`) and "Video upload limit (Mbit/s)". The upload limit choices are Auto, 3, 6, 10, and 20 Mbit/s.
- The share hotkey is on the Shortcuts page.

### Share hotkey

The `share` hotkey runs this logic:

1. If the user is sharing, stop the share.
2. Otherwise, if a source was chosen earlier in this run and it still exists, start the share with that source.
3. Otherwise, bring the window to the front and open the picker.

## 8.11 Testing

### Pure Go tests: `internal/vstream`

This package has no Windows dependencies. It is fully tested.

- Tests are table-driven.
- All clocks are injected, so tests run without real time.
- The cases cover loss, reordering, duplication, sequence wrap-around, and hostile input. Hostile input includes huge fragment counts, wrong fragment counts, and conflicting fragments.
- The tests cover the packetizer, the assembler, the rate controller, and the pacer.

### Media tests: `internal/vcodec` and `internal/screen`

- Encode synthetic frames with the software encoder, and with the hardware encoder when one is present. Decode the result. Check the output size, and check that the PSNR is at least 30 dB on a static pattern.
- Check that a forced keyframe works.
- Check that a bitrate change works.
- Each test calls `t.Skip` when Media Foundation or the encoder is not available. The CI runner may not have Media Foundation.

### Diagnostic command

`go test -run TestDiag -v` runs only when the environment variable `SQUADVOICE_DIAG=1` is set. It captures the primary monitor for 5 s at 1080p30 and 720p30, and encodes 720p30 again with the software encoder. It reports:

- the encoder in use,
- capture frame rate,
- encode time per frame,
- CPU use,
- bitrate.

### Before a release

- `GOOS=linux go vet ./...` must still pass. This checks the `_other.go` stubs.
- `go test ./internal/appaudio -run Diag -v` with `SQUADVOICE_DIAG=1` captures real process loopback audio (see 8.12). It plays nothing and touches no window.
- The protocol parsers must be bounds-checked, and covered by fuzz tests, as listed in [07-security.md](07-security.md) section 7.5.

## 8.12 Share sound

A share can carry sound. It is an option the sharer chooses before sharing (`shareAudio`, off by default). Nothing is captured unless it is on and a share is running.

### What is captured

| Source | Captured sound |
|--------|----------------|
| A window | The sound of that window's program and the programs it started (the process tree of its PID) |
| A whole screen | Everything the computer plays, except SquadVoice itself. Excluding our own process tree means the voices of the room do not come back as echo |

Capture is **process loopback**: `ActivateAudioInterfaceAsync` on the virtual device `VAD\Process_Loopback` with an `AUDIOCLIENT_ACTIVATION_PARAMS` of type `PROCESS_LOOPBACK` and mode `INCLUDE_TARGET_PROCESS_TREE` (window) or `EXCLUDE_TARGET_PROCESS_TREE` with our own PID (screen). It needs Windows 10 version 2004 (build 19041) or newer. Below that the option is disabled in the UI with the reason "Needs Windows 10 version 2004 or newer.", and a share that was started anyway runs without sound and the status panel says why. A sound that cannot be started never stops the video.

The code is the standalone package `internal/appaudio` (no dependency on the rest of the app; a music player is meant to reuse it):

- `Supported()` checks the Windows build and that the API exists.
- `Start(Config{PID, Mode, OnFrame, OnState})` opens the capture on a dedicated, OS-thread-locked goroutine in the COM MTA with MMCSS "Pro Audio" priority, like the voice audio threads. It returns once Windows accepted the activation.
- `ListSessions()` lists the applications that have an audio session on any playback device (PID, exe name, display name, whether active, whether it is the system sounds) through `IAudioSessionManager2` and `IAudioSessionEnumerator`. `Producing` filters the active ones.
- The completion handler `IActivateAudioInterfaceCompletionHandler` is a COM object written in Go: a vtable of `syscall.NewCallback` functions, a reference count, and `QueryInterface` that also answers `IAgileObject` (the activation calls back from a Windows thread). The caller waits on an event with a 5 s timeout.
- The stream format is explicit (a process loopback client has no mix format): 48 kHz stereo float32, flags `AUDCLNT_STREAMFLAGS_LOOPBACK | EVENTCALLBACK`, with a 16-bit PCM fallback.
- Frames are delivered as **20 ms, 960 x 2 interleaved float32**. The system sends no packets while the target is quiet and sometimes sends packets of zeros without the silent flag; the framer turns both into frames flagged `Silent` at a steady 20 ms cadence, so a consumer always has a clock.
- If the target process exits the capture ends with `ErrTargetExited` (`OnState(StateEnded, ...)`). If the device fails (invalidated, removed) it is reopened after 0.5 s, up to 6 times in 30 s, then it ends with the error.

### Encoding

Stereo Opus, application AUDIO, 20 ms frames, constrained VBR at **96 kbit/s**, or **64 kbit/s** while the video rate control is low (target under 500 kbit/s, or loss of 8% or more; back at 700 kbit/s and under 4% loss). In-band FEC is on with a packet-loss hint of at least 5% (the worst loss reported for the share if higher). `internal/codec` has separate `MusicEncoder` and `MusicDecoder` types; the voice codec (mono, VoIP, CBR) is untouched. The largest packet seen in tests is 352 bytes, under the 400-byte limit.

Note that Opus uses CELT for music at these rates. CELT frames carry no in-band FEC data, so what repairs a lost frame in practice is packet loss concealment; the FEC bit takes effect when the encoder picks SILK or hybrid mode.

**DTX.** The sender counts consecutive silent frames (flagged silent or all samples below half a 16-bit step). Silence of up to one second is sent normally (a few dozen bytes per frame). After 50 silent frames in a row (1 s) it sends one frame with the DTX flag and then sends nothing. The first frame of sound sends at once, with the next sequence number. `seq` counts frames sent, not frame times, so a pause is not a loss; the receiver ends the run at the DTX flag and starts a new one with the next packet, with no concealment in between. Nothing is sent while the share is paused or the link is down.

### Timing and budget

The sound `ts` is on the clock of the video `ts` (ms since the share started). The sound is sent directly from the capture thread, not through the video pacer, so a keyframe never delays it.

The sound rate counts against the host's budget: the budget the server reports (upload limit divided by viewers) is reduced by the sound rate in use while the sound is being sent, and the video rate control gets the rest. The loss figure reported by viewers stays about video.

### Relay

The server relays sound only to the watchers of that sharer, never back, with a sender rate limit of 100 packets/s (burst 50), and only while the share is active, not paused, announced sound (ShareState bit 2) and the stream epoch matches. It does not remember sound packets (no NACK). In the pacer each viewer queue has a **priority lane**: sound goes out first in the next 2 ms tick, ahead of any queued video, and is not charged against the video drain rate for leaving. Its bytes still reduce the video credit of that queue and of the aggregate cap, so video pays for it. The lane holds 64 packets. Sound bytes count in the meter as screen share traffic (like video).

### Viewer

For each watched sharer the engine keeps an `AudioReceiver`: a stereo Opus decoder behind a jitter buffer (`internal/jitter` with a configuration for 1920-value frames: target 80 ms plus 3 x the measured jitter, 80 to 140 ms, and a lip-sync extra on top). Loss is repaired with FEC when the packet has it, else concealed (PLC with a fade-out). A DTX packet ends the run.

Mixing. The render path of the engine is stereo when the render stream supports it (WASAPI does: `audio.StereoRenderStream`). The voices and the notification cues are mono and go to both channels equally; the share sound keeps its stereo image; the sum goes through the master volume and the soft limiter, once per channel. A render stream that can only play mono (the test fakes) gets the share sound downmixed as (L + R) / 2. A deafened user hears nothing (the receiver is still read, so it keeps its pace and stays in step with the picture).

Volume and mute. Each viewer window has a speaker button (mute) and a slider (0 to 200%) in its top bar, shown when the share has sound. They apply to that sound only and are kept per sharer in the config (`shareAudioUsers`, keyed like `users` by the host key and name), separate from the voice volume of the same person.

### Lip-sync

The video is never delayed for the sound. The receiver keeps a smoothed `arrival - ts` for the sound and for the video (the first fragment of each frame) and, every 0.5 s, estimates how much later than the picture the sound is heard: sound lag plus the buffered depth, minus the video lag. Within 200 ms either way nothing happens. If the sound is more than 200 ms late, queued frames are dropped to catch up. If it is more than 200 ms early for 2 s in a row, the buffer gets extra depth (up to 10 frames) and is restarted so the sound waits for the picture. The offset is part of the engine's `ShareAudioView`.

### UI

- The picker has a **Share sound** toggle on both tabs under the other toggles, saved at once, with the sub-line "Only this app's sound is sent." on the Windows tab and "Your computer's sound is sent, without SquadVoice." on the Screens tab. The same toggle is in Settings → Screen share. When the system is too old the toggle is disabled with the reason. In the smallest window (420 x 520) the list of sources shrinks to make room.
- The status panel has a **Sound: On / Off** row (and says why when the sound was asked for but is not there).
- A small speaker next to the LIVE chip in the user list marks a share with sound.

### Config keys

| Key | Values | Default | Notes |
|-----|--------|---------|-------|
| `shareAudio` | `true`, `false` | `false` | A share you start carries sound |
| `shareAudioUsers` | map | empty | Per sharer volume (0 to 200) and mute of the share sound, keyed like `users` |

### Tests

`internal/appaudio` has layout tests for the SDK structs and GUIDs, a COM test that calls the Go handler through its vtable (also from a native thread), tests of the framer, and the diagnostics `TestDiag*`, which run only with `SQUADVOICE_DIAG=1`: they list the audio sessions, capture the system sound without our own process for 3 s, capture the process of an application that is producing sound, and check the end of a capture when the process exits. `internal/codec`, `internal/jitter`, `internal/share`, `internal/server` and `internal/engine` have tests for the stereo round trip with a SNR, loss with real Opus, DTX, the relay and the priority over video, and an end-to-end test over loopback with a synthetic sound source injected through `Options.ShareAudio`.
