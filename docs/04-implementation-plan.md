# 4. Implementation Plan

Phases are sequential. Check an item when its acceptance is met.

The phases below are the v1 build. Later work is recorded in its own chapters: screen share ([08-screen-share.md](08-screen-share.md)), the music player ([09-music-player.md](09-music-player.md)), updates ([10-updates.md](10-updates.md)), and protocol v2 with the private relay ([11-e2e-and-relay.md](11-e2e-and-relay.md), [12-relay.md](12-relay.md)). Checked list of those phases:

- [x] Screen share (chapter 8), including share sound (8.12)
- [x] Music player (chapter 9)
- [x] Updates (chapter 10)
- [x] Protocol v2 roadmap phases 1 to 6 (11.12): end-to-end core, v2 in local mode, private relay, app in relay mode, UI, hardening
- [ ] Protocol v2 roadmap phase 7: release `v2.0.0`

## Phase 0: Documentation

- [x] Write the documentation set in `docs/`

## Phase 1: Protocol, invite, identity

- [x] `internal/proto`: Noise `Noise_IKpsk2_25519_AESGCM_SHA256` handshake via `github.com/flynn/noise` v1.1.0, prologue `squadvoice/2`
- [x] `internal/proto`: Init (0x01) and Response (0x02) encoding and decoding ([02-protocol.md](02-protocol.md) section 2.4 and 2.5)
- [x] `internal/proto`: mac1 computation and constant-time check, performed before any curve operation
- [x] `internal/proto`: PSK selection for invite and member modes
- [x] `internal/proto`: Init timestamp rule per client static key; exact-retransmit cache
- [x] `internal/proto`: Data framing, nonce construction, 1024-entry replay window, split transport keys
- [x] `internal/e2e`: safety code (SHA-256 of `"squadvoice sas2"` and the host and member device keys, 8 Crockford characters)
- [x] `internal/invite`: encode and decode `SQ2-` codes (host public key, secret, candidates, checksum); `SQ1-` codes are recognised and refused
- [x] `internal/invite`: invite ID derivation, expiry, uses, in-memory invite store, revoke
- [x] `internal/identity`: X25519 and Ed25519 identity generation; `identity.bin` encrypted with DPAPI (current user)
- [x] Fuzz tests for every parser in `internal/proto` and `internal/invite`

## Phase 2: Server, client, NAT, admission, loopback tests

- [x] `internal/server`: handshake handling, session table, unconfirmed sessions (5 s)
- [x] `internal/server`: handshake rate limits (per IP and global) and bounded crypto queue on a separate goroutine
- [x] `internal/server`: limits on unconfirmed sessions (8), waiting room (4), waiting per key (1), waiting room timeout (2 min)
- [x] `internal/server`: waiting room, Status (0x07) messages, Allow once, Allow and remember, Deny
- [x] `internal/members`: `members.json` storage (public key, name, date, Ed25519 key); remove member
- [x] `internal/server`: room lock; reconnects of admitted users only while locked
- [x] `internal/server`: kick with key ban until restart; kick forgets remembered device
- [x] `internal/server`: relay rules ([02-protocol.md](02-protocol.md) section 2.9.3), server-set sender user ID, 100 packets/s per user, 400-byte Opus limit (487 sealed, with the 64-byte signature)
- [x] `internal/server`: 10 s silence timeout, roster snapshots, Pong replies, Bye handling
- [x] `internal/client`: Init retransmit (250 ms, 5 s give-up), ping, roster and status handling
- [x] `internal/client`: reconnect after 5 s silence with backoff 0.5 s to 5 s; no reconnect after denied or kicked
- [x] `internal/client`: saved rooms, rejoin as member, invite update when the host IP changes
- [x] `internal/nat`: STUN (transaction ID and source address check), UPnP (mapping removed on stop), PCP and NAT-PMP, local address discovery
- [x] Loopback tests on `127.0.0.1` covering handshake, approval, relay, and reconnect
- [x] Loopback tests with simulated packet loss

## Phase 3: Codec, DSP, jitter

- [x] `internal/codec`: thin gopus wrapper, CBR at the selected quality (20, 28 or 40 kbps), decode wrapped in `recover`
- [x] `internal/dsp`: high-pass filter (80 Hz)
- [x] `internal/dsp`: noise suppressor (maximum 12 dB attenuation)
- [x] `internal/dsp`: AGC
- [x] `internal/dsp`: voice gate (voice activation with RFC 6562 hang time; push-to-talk release delay 150 ms)
- [x] `internal/dsp`: soft limiter
- [x] `internal/jitter`: adaptive jitter buffer, FEC, PLC, drift correction

## Phase 4: WASAPI audio

- [x] `internal/audio`: device enumeration and selection
- [x] `internal/audio`: event-driven shared-mode capture
- [x] `internal/audio`: event-driven shared-mode render
- [x] `internal/audio`: AUTOCONVERTPCM and SRC_DEFAULT_QUALITY
- [x] `internal/audio`: MMCSS "Pro Audio" on locked OS threads
- [x] `internal/audio`: reopen every 500 ms on device loss; follow default device changes

## Phase 5: Engine

- [x] `internal/engine`: join audio, dsp, codec, jitter, and client
- [x] `internal/engine`: capture-to-network and network-to-render paths
- [x] `internal/engine`: mute, deafen, and voice activation or push-to-talk

## Phase 6: Hotkeys, configuration, UI

- [x] `internal/hotkey`: GetAsyncKeyState polling every 15 ms; default bindings from [05-user-guide.md](05-user-guide.md)
- [x] `internal/config`: load and save `%AppData%\SquadVoice\config.json`
- [x] `internal/ui`: host, join by invite, copy invite (the invite text is never displayed)
- [x] `internal/ui`: invite manager: create (expiry and uses options), list, revoke
- [x] `internal/ui`: approval prompts with the safety code, Allow once, Allow and remember, Deny
- [x] `internal/ui`: member list: remove member; kick; lock room
- [x] `internal/ui`: saved rooms list and one-click rejoin
- [x] `internal/ui`: mute, deafen, push-to-talk or voice activation
- [x] `internal/ui`: per-user volume and local mute; master and mic volume
- [x] `internal/ui`: input and output device selection
- [x] `internal/ui`: noise suppression and AGC toggles
- [x] `internal/ui`: mic test
- [x] `internal/ui`: speaking indicators, per-user ping and loss
- [x] `internal/ui`: join, leave, and mute sounds (toggle)
- [x] `internal/ui`: automatic reconnect status

## Phase 7: Build, security review, end-to-end test, measurements

- [x] `build.ps1` produces `bin/SquadVoice.exe` (see [06-development.md](06-development.md))
- [x] `go vet ./...` passes
- [x] `go test ./...` passes
- [x] Fuzz tests run without failures
- [x] Security review against [07-security.md](07-security.md), including the hardening checklist
- [x] `govulncheck ./...` passes
- [ ] End-to-end test with multiple users, including approval and waiting room
- [ ] Measure mouth-to-ear latency against the 100-130 ms budget (not measured)
- [ ] Measure host upload bandwidth against the formula in [01-architecture.md](01-architecture.md) (not measured)
- [x] Measure encode and decode time per frame
