# 1. Architecture

## 1.1 Topology

SquadVoice uses a star topology with the host as a relay (SFU):

- One user clicks **Host**. That user's process runs a server and a client.
- The other users join with an invite and connect only to the host.
- The server forwards Opus packets to the other users. It never mixes or transcodes audio, and since protocol v2 it cannot read them: every packet is sealed end to end between the members, and the server routes by a small clear header (see 1.9 and [11-e2e-and-relay.md](11-e2e-and-relay.md)).
- Screen sharing (a secondary feature) is relayed the same way: the host forwards each share to the users watching it. See section 1.8.
- Admission is controlled by the host: invites, approval, and membership. See [07-security.md](07-security.md).

## 1.2 Hosting user

In local mode the hosting user's client connects to its own server over `127.0.0.1` UDP. There is no special network path. In relay mode the forwarder is a private relay program (`squadvoice-relay`, see [12-relay.md](12-relay.md)) instead of the host's own app; the room lives on the relay, the owner is a member client with owner rights, and the room stays open while the owner is away (see [11-e2e-and-relay.md](11-e2e-and-relay.md)). For its Noise session with the server the client authenticates with a fresh random X25519 keypair generated in-process for each run; the server knows this key as the "host key", registered in-process at startup, and it is never written to disk. The client's *end-to-end* identity is the device identity (X25519 and Ed25519 from `identity.bin`), the same one that invites and saved rooms pin: the host's member client is the room authority that signs the member list. The server part of the app is just a forwarder and holds no content key.

Kick, server-mute, room lock, and member management are direct in-process method calls on the server. They are not wire messages.

## 1.3 Packages

| Package | Responsibility |
|---------|----------------|
| `cmd/squadvoice` | Main program |
| `internal/proto` | Wire formats, Noise handshake, transport framing, replay window, sealed-content framing |
| `internal/invite` | Invite code encoding and decoding, invite IDs, invite lifecycle |
| `internal/identity` | Long-term device identity (X25519 and Ed25519); DPAPI-protected storage in `identity.bin` |
| `internal/e2e` | End-to-end crypto core: signed member list, registry and rules, pairwise Noise channels, sender and share keys, sealing, keyring, safety code |
| `internal/roomstate` | The host's room ID and the counters of epochs and document versions (`room.json`) |
| `internal/hostdocs` | The host's signed registry of remembered members and room rules |
| `internal/hostroom` | The state of each hosted room, kept apart: members, room ID, documents and policies (14.6) |
| `internal/members` | Remembered members (`members.json`) and approval state |
| `internal/server` | Blind forwarder: waiting room, admission, limits, routing by clear headers, caches and repairs of sealed packets |
| `internal/client` | Client session: connect, reconnect, ping, roster, status, rooms |
| `internal/nat` | STUN, port mapping (PCP, NAT-PMP, UPnP) with the record of what was mapped, local address discovery |
| `internal/jitter` | Adaptive jitter buffer |
| `internal/sched` | Process priority and Windows power throttling while in a room |
| `internal/qos` | Windows qWAVE voice traffic marking (best effort) |
| `internal/codec` | Thin wrapper around gopus |
| `internal/dsp` | High-pass filter, echo canceller hook, noise suppression stages (Standard and AI), AGC, voice gate, limiter |
| `internal/rnnoise` | Pure Go port of RNNoise v0.1.1 for the AI noise suppression mode (weights embedded, no cgo) |
| `internal/aec` | Acoustic echo canceller (delay estimation and drift tracking, multi-delay frequency domain adaptive filter in the style of Speex MDF, residual echo suppressor, output guard). Pure Go, no Windows dependencies. Runs in the capture chain while echo cancellation is active (see 03-audio-pipeline.md, 3.3.2) |
| `internal/audio` | WASAPI devices, capture, render, and the loopback of the output device (the echo canceller's reference; `refpair.go`, `refsource.go`, `loopback_windows.go`, `formfactor.go`) |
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
| `internal/tray` | Notification-area icon, menu, tooltip and balloon notifications |
| `internal/update` | Checks GitHub for a new release, verifies it against an embedded Ed25519 key, swaps the executable |
| `internal/resume` | Short-lived encrypted state that lets the app restart for an update without ending the call |
| `internal/appaudio` | Sound of one application, or of the system except one application, through WASAPI process loopback (share sound) |
| `internal/udpsock` | Opens UDP sockets with the options SquadVoice needs |
| `internal/atomicfile` | Writes files so that a crash never leaves a torn file |
| `internal/relay` | Program logic of `squadvoice-relay`: state directory, command line, run loop around the server's relay mode |
| `internal/relaywire` | Relay address (SQR1), claim code and owner control messages shared by the relay and its owner; parsers treat input as hostile |
| `internal/relayctl` | Owner's side of a private relay: control messages, claiming a relay, a small transport session |
| `internal/relaystore` | The private relays the owner has claimed (`relays.json`); no secret is stored |
| `cmd/squadvoice-relay` | Private relay server program, released for Linux only |

Dependency rule: `internal/server` has no dependency on `internal/audio` or `internal/ui`.

## 1.4 Dependencies

| Purpose | Library |
|---------|---------|
| Opus | `github.com/thesyncim/gopus` v0.2.11 |
| Noise handshake | `github.com/flynn/noise` v1.1.0 |
| Other cryptographic primitives | `golang.org/x/crypto` (current), Go standard library |
| Identity protection | Windows DPAPI (`CryptProtectData`) |
| WASAPI | Direct COM vtable calls through `golang.org/x/sys/windows`. No third-party audio library (go-wca is not used) |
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
- Approximate network use per active stream while talking: 79 kbit/s (Low), 87 kbit/s (Medium), 99 kbit/s (High). Since protocol v2 every voice packet carries 91 more bytes than v1 (23 for the end-to-end seal, 4 for the key epoch, 64 for the sender's signature), which is about 36 kbit/s more than the 43, 51 and 63 kbit/s of protocol v1.
- Silent users send only pings.
- Host upload = active speakers x (users - 1) x per-stream rate (87 kbit/s at Medium).
- Example: 8 users, 2 speaking, Medium: 2 x 7 x 87 kbit/s = 1.22 Mbit/s.
- Screen sharing video is separate from voice. The host uploads one copy of a share per viewer. See section 1.8 and [08-screen-share.md](08-screen-share.md) section 8.3.

## 1.7 Threading and buffers

- Server: one reader goroutine for voice, reused buffers, zero allocations on the forwarding path.
- Handshake cryptography: separate goroutine with a bounded queue, so handshakes cannot delay voice.
- Socket buffers: 1 MiB to receive, 256 KiB to send.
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
HOST          internal/server   relay of sealed packets to watchers only, 1024-packet cache per stream,
                                uplink NACKs, one video pacer per viewer
   |  VideoS2C, inside the existing session
   v
VIEWER        internal/vstream  assembler (reorder, NACK, keyframe chain)
              internal/vcodec   H.264 decoder (Microsoft decoder)
              internal/share    viewer state, NV12 to RGBA
              internal/ui       viewer window
```

- Video uses the existing encrypted session for the hop and is sealed end to end with the sharer's share key, which only the watchers hold. It has no separate ports or handshake.
- Voice has its own path through the server and the client, and never waits for video.
- Quality adapts to loss, round-trip time, and the host upload limit. Lost packets are repaired by NACK, and a keyframe is requested when a picture cannot be repaired.
- The sound of the shared window or app goes along only when the sharer turns on share sound (off by default, see 8.12); it is sealed with the same share key.

The design, the wire messages, and the limits are in [08-screen-share.md](08-screen-share.md). The wire format is in [02-protocol.md](02-protocol.md) section 2.9.

## 1.9 End-to-end layer

Two layers, so that the part of the app that forwards packets never holds a key for them (details: [11-e2e-and-relay.md](11-e2e-and-relay.md), wire formats: [02-protocol.md](02-protocol.md)):

```
member client                    forwarder (internal/server)               member client
internal/client  --- Noise, per hop --->  routes by a clear header  --- Noise, per hop --->  internal/client
   seals/opens content with sender keys (internal/e2e)        never holds a content key
```

- **Transport** (per hop, unchanged from protocol v1): Noise between each member and the forwarder.
- **Content**: voice, share video and sound, music, track data and names are sealed with AES-256-GCM and signed with the sender's device key (Ed25519). A room sender key (one per member and roster epoch) seals voice and music; the sharer's share key seals a share and goes only to its watchers. The clear routing header is the additional data of the seal.
- **Who is in the room**: the host's member client signs the member list (names, device keys). Members accept lists only from the host key pinned by the invite or saved room, and open Noise channels to each other through the forwarder (`internal/client/pair.go`) to exchange keys.
- **The host's two roles** are separate: the server part forwards, the member client (with the device identity) is the room authority. They talk over loopback like any other client.
- **Persisted state of the host**: `room.json` (room ID, epoch and version counters), `members.json`, `registry.sig` and `rules.sig` (signed documents), `relays.json` (private relays the owner has claimed) and `portmap.json` (port mappings and the record of what was mapped). Keys are never persisted.

## 1.10 Latency

Expected mouth-to-ear latency: about 100-130 ms plus network latency. Noise suppression adds 5 ms (Standard) or 10 ms (AI) of delay, and echo cancellation adds 10 ms while it is active; see [03-audio-pipeline.md](03-audio-pipeline.md). Screen sharing has its own delay, which is not part of these figures.

## 1.11 Scope limits

- Voice, and screen sharing as a secondary feature (section 1.8). There is no text chat.
- Echo cancellation covers the microphone only. On Auto it is off for headphones and headsets, so headphone users need no change.
- Maximum 16 users.
- Windows only.
