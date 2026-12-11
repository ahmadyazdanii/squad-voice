# 1. Architecture

## 1.1 Topology

SquadVoice uses a star topology with the host as a relay (SFU):

- One user clicks **Host**. That user's process runs a server and a client.
- The other users join with an invite and connect only to the host.
- The server forwards Opus packets to the other users. It never mixes or transcodes audio.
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
| `internal/engine` | Joins audio, dsp, codec, jitter, and client |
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

## 1.7 Threading and buffers

- Server: one reader goroutine for voice, reused buffers, zero allocations on the forwarding path.
- Handshake cryptography: separate goroutine with a bounded queue, so handshakes cannot delay voice.
- Socket buffers: 256 KiB.
- Audio threads: locked OS thread, registered with MMCSS as "Pro Audio".
- While in a room, the process runs at ABOVE_NORMAL priority with Windows power throttling off. Both are restored on leaving the room.
- Voice packets are marked as voice traffic through Windows qWAVE. This is best effort and helps on Wi-Fi. It is not applied on loopback.

## 1.8 Latency

Expected mouth-to-ear latency: about 100-130 ms plus network latency. Noise suppression adds 5 ms (Standard) or 10 ms (AI) of delay; see [03-audio-pipeline.md](03-audio-pipeline.md).

## 1.9 Scope limits

- Voice only. There is no text chat.
- Echo cancellation is not included. Headphones are assumed.
- Maximum 16 users.
- Windows only.
