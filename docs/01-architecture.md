# 1. Architecture

## 1.1 Topology

SquadVoice uses a star topology with the host as a relay (SFU):

- One user clicks **Host**. That user's process runs a server and a client.
- The other users join with an invite and connect only to the host.
- The server forwards Opus packets to the other users. It never mixes or transcodes audio.
- Screen sharing (a secondary feature) is relayed the same way: the host forwards each share to the users watching it. See section 1.8.
- Admission is controlled by the host: invites, approval, and membership. See [07-security.md](07-security.md).

## 1.2 Hosting user

The hosting user's client connects to its own server over `127.0.0.1` UDP. There is no special network path. The client authenticates with a fresh random X25519 keypair generated in-process for each run. The server knows this key as the "host key", which is registered in-process at startup. The host key is never written to disk.

Kick, server-mute, room lock, and member management are direct in-process method calls on the server. They are not wire messages.

## 1.3 Packages

| Package | Responsibility |
|---------|----------------|
| `cmd/squadvoice` | Main program |
| `internal/proto` | Wire formats, Noise handshake, transport framing, replay window, safety code |
| `internal/invite` | Invite code encoding and decoding, invite IDs, invite lifecycle |
| `internal/identity` | Long-term X25519 identity; DPAPI-protected storage in `identity.bin` |
| `internal/members` | Remembered members (`members.json`) and approval state |
| `internal/server` | Relay, waiting room, admission, limits |
| `internal/client` | Client session: connect, reconnect, ping, roster, status, rooms |
| `internal/nat` | STUN, UPnP, local address discovery |
| `internal/jitter` | Adaptive jitter buffer |
| `internal/sched` | Process priority and Windows power throttling while in a room |
| `internal/qos` | Windows qWAVE voice traffic marking (best effort) |
| `internal/codec` | Thin wrapper around gopus |
| `internal/dsp` | High-pass filter, noise suppression stages (Standard and AI), AGC, voice gate, limiter |
| `internal/rnnoise` | Pure Go port of RNNoise v0.1.1 for the AI noise suppression mode (weights embedded, no cgo) |
| `internal/audio` | WASAPI devices, capture, render |
| `internal/vstream` | Screen share video: packetizer, assembler (reorder, NACK, keyframe chain), rate control, pacer. Pure Go, no Windows dependencies |
| `internal/screen` | Window and monitor capture with Windows.Graphics.Capture, GPU conversion to NV12. Windows only; `_other.go` stubs elsewhere |
| `internal/vcodec` | H.264 encoder and decoder through Media Foundation, without cgo. Windows only; stubs elsewhere |
| `internal/share` | Sharer and viewer: connects capture, encoder, and packetizer (sharer), or assembler, decoder, and conversion (viewer) |
| `internal/music` | Music player: player (capture, Opus, DTX, repair ring), listener (jitter buffer, NACK, decode), ducking envelope |
| `internal/media` | Windows System Media Transport Controls: now playing, transport buttons, cover re-encoding |
| `internal/engine` | Joins audio, dsp, codec, jitter, screen sharing, and client |
| `internal/hotkey` | Global hotkeys |
| `internal/config` | Settings persistence |
| `internal/ui` | User interface |

Dependency rule: `internal/server` has no dependency on `internal/audio` or `internal/ui`.

## 1.4 Dependencies

| Purpose | Library |
|---------|---------|
| Opus | `github.com/thesyncim/gopus` v0.2.11 |
| Noise handshake | `github.com/flynn/noise` v1.1.0 |
| Other cryptographic primitives | `golang.org/x/crypto` (current), Go standard library |
| Identity protection | Windows DPAPI (`CryptProtectData`) |
| WASAPI | `github.com/moutend/go-wca`, or direct COM vtable calls where the library falls short |
| UI | `gioui.org` (native window, one process, redraws only on change) |
| UPnP | `github.com/huin/goupnp` |

Build constraints are listed in [06-development.md](06-development.md).

## 1.5 Performance figures

Measured on an i7-13620H:

| Operation | Time per 20 ms frame | Allocations |
|-----------|----------------------|-------------|
| Opus encode | 0.25 ms | - |
| Opus decode | 0.024 ms | 0 |
| RNNoise (AI noise suppression) | about 0.3 ms | - |

## 1.6 Bandwidth

- Voice stream: Opus CBR at the selected voice quality (Low 20 kbps, Medium 28 kbps by default, High 40 kbps), 50 packets/s.
- Approximate network use per active stream while talking: 43 kbit/s (Low), 51 kbit/s (Medium), 63 kbit/s (High).
- Silent users send only pings.
- Host upload = active speakers x (users - 1) x per-stream rate (51 kbit/s at Medium).
- Example: 8 users, 2 speaking, Medium: 2 x 7 x 51 kbit/s = 0.7 Mbit/s.
- Screen sharing video is separate from voice. The host uploads one copy of a share per viewer. See section 1.8 and [08-screen-share.md](08-screen-share.md) section 8.3.

## 1.7 Threading and buffers

- Server: one reader goroutine for voice, reused buffers, zero allocations on the forwarding path.
- Handshake cryptography: separate goroutine with a bounded queue, so handshakes cannot delay voice.
- Socket buffers: 256 KiB.
- Audio threads: locked OS thread, registered with MMCSS as "Pro Audio".
- While in a room, the process runs at ABOVE_NORMAL priority with Windows power throttling off. Both are restored on leaving the room.
- Voice packets are marked as voice traffic through Windows qWAVE. This is best effort and helps on Wi-Fi. It is not applied on loopback.
- Screen sharing threads, all in the same process:
  - Sharer, capture thread: a locked OS thread at below-normal thread priority. It gets each frame, converts it on the GPU, encodes it, packetizes it, and queues the packets.
  - Encoder worker (sharer) and decoder worker (viewer): locked OS threads with COM initialized. The encoder and decoder run on them, and the caller waits for each result.
  - Sharer, sender goroutine: drains the pacer into the network. Voice and pings never wait behind it.
  - Sharer, control goroutine: rate control every 500 ms, ShareState every 1 s, and feedback (NACKs, keyframe requests).
  - Viewer, one goroutine for each watched share: polls the assembler every 10 ms and hands complete frames to the decoder worker. The NV12 to RGBA conversion splits the rows across CPU cores.
  - Server, video loop: a goroutine that runs only while a share or queued video exists. It ticks every 2 ms.

## 1.8 Screen sharing

A sharer captures one window or one monitor. The video is encoded on the sharer's PC and sent to the host. The host relays it only to the users who watch that share. Each viewer rebuilds the frames and decodes them.

```
SHARER        internal/screen   capture (window or monitor), GPU convert to NV12
              internal/vcodec   H.264 encoder (hardware, or Microsoft software)
              internal/vstream  packetizer, rate control, client pacer
              internal/share    sharer state, one per share
   |  VideoC2S, inside the existing session
   v
HOST          internal/server   relay to watchers only, 1024-packet cache per stream,
                                uplink NACKs, one video pacer per viewer
   |  VideoS2C, inside the existing session
   v
VIEWER        internal/vstream  assembler (reorder, NACK, keyframe chain)
              internal/vcodec   H.264 decoder (Microsoft decoder)
              internal/share    viewer state, NV12 to RGBA
              internal/ui       viewer window
```

- Video uses the existing encrypted session. It has no separate keys, ports, or handshake.
- Voice has its own path through the server and the client, and never waits for video.
- Quality adapts to loss, round-trip time, and the host upload limit. Lost packets are repaired by NACK, and a keyframe is requested when a picture cannot be repaired.
- No game or system audio is shared.

The design, the wire messages, and the limits are in [08-screen-share.md](08-screen-share.md). The wire format is in [02-protocol.md](02-protocol.md) section 2.9.

## 1.9 Latency

Expected mouth-to-ear latency: about 100-130 ms plus network latency. Noise suppression adds 5 ms (Standard) or 10 ms (AI) of delay; see [03-audio-pipeline.md](03-audio-pipeline.md). Screen sharing has its own delay, which is not part of these figures.

## 1.10 Scope limits

- Voice, and screen sharing as a secondary feature (section 1.8). There is no text chat.
- Echo cancellation is not included. Headphones are assumed.
- Maximum 16 users.
- Windows only.
