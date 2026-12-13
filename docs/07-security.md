# 7. Security

This document describes the security design of SquadVoice: threat model, join flow, cryptography, hardening checklist, and known limits. Wire formats are in [02-protocol.md](02-protocol.md).

## 7.1 Threat model

| Party | Trust |
|-------|-------|
| Host | Trusted to relay. The host can technically access all audio and shared screens (see 7.6). |
| Admitted participants | Trusted to be who their approved key says. They cannot impersonate each other. |
| Strangers on the internet | Untrusted. They can send datagrams to the UDP port; they must not get a reply or a session without a valid invite or membership. |
| Holder of a leaked invite | Can attempt to join until the invite is used, expired, or revoked. Stopped by approval (7.2). |
| Network observers | Can see packet sizes, timing, and the host's IP address. Cannot read content. |

Out of scope: malware on a participant's PC (see 7.6).

## 7.2 Identity

- Each install has a long-term **X25519 static key** pair. This is the device identity.
- The private key is stored in `%AppData%\SquadVoice\identity.bin`, encrypted with **Windows DPAPI** (`CryptProtectData`, current user scope).
- Clients **pin the host's static public key** from the invite (or from a saved room).
- The hosting user's own client uses a **fresh random keypair generated in-process per run**. It is registered with the server as the "host key". No file is written for it.

## 7.3 Join flow

1. The host creates an invite and sends it privately to one friend.
2. The friend pastes the invite into SquadVoice.
3. After the handshake, the friend is in the **waiting room**: not in the roster, hears nothing, and voice packets are dropped.
4. Both sides display the same **safety code**: 8 Crockford characters in the form `XXXX-XXXX`, equal to the first 5 bytes of SHA-256(`"squadvoice sas"` || Noise handshake hash).
5. The friends compare the safety code over another channel (a call or a message). A mismatch means interception or a stolen invite: the host denies.
6. The host chooses one of:
   - **Allow once**: lasts until the host restarts the server, so reconnects work.
   - **Allow and remember**: the device is stored in `members.json` on the host (public key, name, date). Later joins need no invite and no approval.
   - **Deny**.
7. An invite with uses left is reserved to the waiting client key. A use is consumed when the host allows or denies.

Member management on the host:

- **Remove a remembered member**: removes the stored entry and disconnects the member.
- **Kick**: disconnects the client and bans its key until the server restarts. Kicking also forgets a remembered device.
- **Lock room**: no new sessions, except reconnects of people already admitted in this run.

Rejoin for clients:

- The client saves **rooms** (host public key, candidates, label) for one-click rejoin as a member.
- If the host's IP address changed, a fresh invite updates the room. A remembered member is admitted without approval, and the invite is not consumed.

## 7.4 Cryptography

| Item | Value |
|------|-------|
| Handshake pattern | `Noise_IKpsk2_25519_AESGCM_SHA256` |
| Library | `github.com/flynn/noise` v1.1.0; `golang.org/x/crypto` (current) |
| Roles | client = initiator, host = responder |
| Prologue | `squadvoice/1` |
| Properties | mutual authentication, forward secrecy, encrypted client identity |
| Transport keys | the two Noise split keys (AES-256-GCM) |
| Transport counter | explicit counter with a 1024-entry replay window (Noise section 11.4) |

Other cryptographic elements:

- **mac1**: HMAC-SHA256 keyed by SHA-256(`"squadvoice mac1"` || host static public key). Checked first, in constant time, before any curve operation. See [02-protocol.md](02-protocol.md) 2.4.4.
- **Invite ID**: first 8 bytes of SHA-256(`"squadvoice invite id"` || secret).
- **Safety code**: first 5 bytes of SHA-256(`"squadvoice sas"` || Noise handshake hash), 8 Crockford characters.
- **Key lifetime**: keys last one session. There is no mid-session rekey.

## 7.5 Hardening checklist

Items to verify before a release:

- [ ] mac1 is checked before any X25519 operation, in constant time
- [ ] Strangers without the host public key receive no reply
- [ ] A rejected datagram produces no reply of any kind
- [ ] Handshake rate limits are enforced (per IP and global)
- [ ] Unconfirmed session and waiting room limits are enforced
- [ ] Handshake crypto runs on a separate goroutine with a bounded queue
- [ ] Init timestamps are checked per client static key; stale or repeated timestamps are dropped
- [ ] Invites are single-use by default and expire; expired and revoked invites are rejected
- [ ] The UI copies the invite text and never displays it (it contains the host IP address)
- [ ] Identity private key is stored only in DPAPI-protected form
- [ ] The server sets the sender user ID; clients cannot impersonate each other
- [ ] Voice rate limit (100 packets/s per user) and size limit (400-byte Opus) are enforced
- [ ] Video limits are enforced: 1500 packets/s per sharer, 300 retransmissions/s per viewer, one keyframe request per second per stream, and at most two sharers
- [ ] Share sound limits are enforced: 100 packets/s per sharer (burst 50), 400 Opus bytes at most, nothing relayed from a non-sharer, a paused share, or another epoch; the new parsers are covered by the fuzz test
- [ ] Video fragment, frame, and picture size bounds are enforced (1100-byte fragments, 1024 per frame, pictures from 16 x 16 to 1920 x 1088)
- [ ] Opus is CBR at the selected quality (20, 28 or 40 kbps), so packet sizes do not reveal speech level (RFC 6562); packet sizes change only when adaptive FEC switches, which reveals network conditions only
- [ ] Voice gate hang time uses random exponential overhang per RFC 6562
- [ ] Names are sanitized as in 02-protocol.md 2.9.5
- [ ] Every parser is bounds-checked and covered by fuzz tests
- [ ] Opus decoding is wrapped in `recover`
- [ ] The UDP port is open only while hosting
- [ ] The UPnP mapping is removed when the server stops
- [ ] STUN responses are accepted only with the matching transaction ID from the queried address
- [ ] No secrets in logs
- [ ] No accounts, telemetry, or third-party servers; STUN is used only to learn the public IP address
- [ ] `govulncheck ./...` passes before each release

## 7.6 Known limits

- **The host can access all audio and shared screens.** The host relays audio and screen shares, so the host sees decrypted content. Encryption is hop-by-hop, like DTLS-SRTP SFUs. Participants do not get end-to-end encryption from each other.
- **Participants see the host's IP address.** The invite contains the host's candidate addresses.
- **Metadata is visible.** Encryption hides content, not who talks when. Packet timing and sizes are observable.
- **Malware on a participant's PC is not protected against.**
- **No mid-session rekey.** Keys last one session.
- **Unsigned executable.** Windows SmartScreen warns on first run. (The in-app updater does not rely on code signing: it verifies its own signature, section 7.9.)

## 7.7 Screen sharing

Screen sharing runs inside the same encrypted session as voice, and the host controls it the same way. The design is in [08-screen-share.md](08-screen-share.md) section 8.8.

Encryption and identity:

- Video uses the existing Noise session and AES-256-GCM. It adds no keys, ports, or handshakes.
- The server sets the sender's user ID on every video packet. A client cannot send video as another user.

Share sound:

- Share sound rides the same session and the same keys as voice and video (payload types `0x10` and `0x11`). It adds nothing to the handshake and opens no port. The server sets the sharer's ID on every sound packet, and relays it only to the users who watch that share, never to the sharer.
- **Nothing is captured unless it is enabled.** The option "Share sound" is off by default. With it off, the sharer's PC opens no audio capture at all. With it on, the sound of the shared window's program is captured (a window share), or the sound of the whole computer without SquadVoice itself (a screen share, so that the voices of the room are not sent back). The status panel shows "Sound: On" while it is captured, and the roster shows a speaker next to the LIVE chip. A paused share sends no sound.
- The host can hear a share's sound, like the picture and the voices, because it relays them (see 7.6).
- Limits: a sharer may send 100 sound packets per second, with bursts of 50. A packet has at most 400 Opus bytes. The server drops sound from users who are not sharing, from a paused share, from a share that did not announce sound in its ShareState, and with a stale stream epoch. The viewer decodes the sound of a share only while it watches it, and the Opus decoder recovers from corrupt packets.

Host control:

- The host chooses who may share: everyone, only the host, or nobody.
- The host can stop any share at any time. A user who is muted by the host cannot share.
- The server allows at most two sharers at a time.

Viewing is opt-in:

- The server sends a share only to users who chose to watch it. It never sends video to the sharer.
- A viewer decodes nothing until the user watches a share.

Decoder and parser bounds:

- A fragment is at most 1100 bytes, and a frame has at most 1024 fragments.
- The viewer holds at most 64 frames and 4 MiB of incomplete frames.
- The decoder refuses pictures larger than 1920 x 1088 or smaller than 16 x 16, and rebuilds itself.
- The server never parses H.264. It checks only the headers and the bounds.

Rate limits and no amplification:

- A sharer may send 1500 video packets per second, with bursts of 600. Packets above the limit are dropped.
- A viewer may send 50 feedback messages per second. ShareState and Watch use the control limit of 10 per second, with bursts of 20.
- A viewer may ask for at most 300 retransmitted packets per second. Retransmissions go only to that viewer.
- Keyframe requests are limited to one per second for each stream.
- Each viewer has its own send queue, so a slow viewer does not hold up other viewers or voice.

Privacy indicators:

- While sharing, the share button is red with a LIVE dot. The tray has a "Stop sharing" item, and its tooltip says "Sharing screen".
- Windows draws a yellow border around the window or monitor being shared. SquadVoice leaves it on.
- While you share a whole screen, SquadVoice's own windows are excluded from capture by default (the option "Hide SquadVoice from the share" can turn this off). At other times they are not excluded, so screenshots and recordings of SquadVoice work normally.
- Nothing starts automatically. The chosen source is not saved.
- Capturing sound is a separate choice that is off by default. Windows shows no extra border for it.

Metadata and host access:

- The host relays the picture, so the host can see it, in the same way the host can hear voice (see 7.6).
- Packet sizes and timing show that a share is running, as they do for voice.

## 7.8 Music player

The music player runs inside the same encrypted session as voice and share sound (payload types `0x12` to `0x18`). It adds no keys, ports or handshakes. The design is in [09-music-player.md](09-music-player.md).

- **Only the chosen app is captured, and nothing else.** The player picks one application; Windows process loopback then delivers only the sound of that process tree. The microphone, other apps and the system sounds are not part of it. With no music started, no capture is open.
- **Stop at any time.** The player stops it from the Music player card or the tray menu; closing the app ends the capture and so the music; leaving the room ends it. The server drops a stream that is not refreshed for 3 s.
- **Host control.** The host chooses who may play (everyone, only the host, nobody), can stop anyone's music at any time (the stop is sticky until the player's client acknowledges it), and a user muted by the host cannot play. At most one stream exists.
- **The server sets the player's ID** on every audio packet and every MusicInfo, so a client cannot play as another user. Audio and track data are accepted only from the owner of the stream with the current epoch.
- **Limits.** A player may send 100 audio packets per second (burst 50), 2 track text messages per second and 30 cover chunks per second; a listener may send 20 NACK messages per second and is repaired at most 150 frames per second. Opus payloads are at most 1000 bytes for music (320 kbit/s needs about 800; voice and share sound stay at 400). Texts (app name, title, artist) are sanitized like user names (no control, bidi or invisible characters, bounded length). A cover is at most 12 KB; the receiver checks its announced length, that it is a JPEG and that it is at most 512 x 512 before it is decoded for display, and the player re-encodes covers to 96 x 96 locally, with a decoder that refuses pictures of more than 16 million pixels.
- **Listening is local.** Deafened users and users who muted the Music player are not sent the audio. Volume and mute are kept on the listener's PC only.
- **The host hears it,** like all relayed audio (see 7.6).
- **Copyright.** The music is whatever the player's app plays. SquadVoice does not store or record it; the host relays it and keeps only the last 2.5 s in memory for repairs. Players are responsible for what they play and for the terms of the service they play it from.


## 7.9 Updates

The design is in [10-updates.md](10-updates.md). The checklist:

- **Signed, versioned, domain-separated manifest.** `update.json` is signed with Ed25519 over `"squadvoice-update-v1\n"` plus its exact bytes. The signature is verified before any field is read. The manifest must be byte-for-byte the canonical encoding.
- **Embedded keys, rotation list.** The public keys are in the executable (`internal/update/keys.go`). Any key of the list is accepted, so a key can be replaced without stranding old installs. A build without a key does not update.
- **Strict network rules.** HTTPS only; the first request only to `api.github.com` or `github.com`; every redirect hop only to `github.com`, `objects.githubusercontent.com` or `release-assets.githubusercontent.com`; at most 5 redirects; normal certificate checks; timeouts; size limits (16 KB manifest, 64-byte signature, 64 MB program). Asset URLs are rebuilt from the tag, not taken from the answer.
- **No downgrade, no replay.** The manifest version must be a stable version strictly greater than the running one, and the tag must match. An old signed manifest is therefore useless.
- **Hash and size bound to the signature.** The program is hashed while it downloads and again just before it is installed. It is renamed atomically, and rolled back if the new program does not start.
- **Self-test before swapping.** The new program must be a 64-bit Windows GUI executable and must answer `--update-selftest` with the expected version within 10 seconds.
- **User consent.** Nothing is restarted or installed without the user choosing it, and never automatically in a room. "After I leave" is also the user's choice.
- **Resume files.** DPAPI (current user) with a purpose string, 2 or 3 minute expiry, a random token on the command line, deleted before they are trusted, refused if corrupt, expired, from the future, for another kind or with a wrong token. Invite secrets exist only in this encrypted file. A banned or unapproved key is never admitted by a resume file (bans and removals are restored with it, and win over the "admitted" list).
- **The signing key lives only in a GitHub Actions secret** (`SQUADVOICE_UPDATE_KEY`), is exposed to one step of the release workflow of a tag build, and is never printed. The step fails when the secret is missing. Tags are created by admins only, point to `main` and cannot be moved.
- **No tracking.** The update check sends an ordinary HTTPS request with the `User-Agent` `SquadVoice/<version>`. No installation id or user name.

Threat notes:

| Attacker | Result |
|----------|--------|
| Network (Wi-Fi, ISP, a proxy with another certificate authority) | Cannot change an update: the certificate check fails, and a changed file fails the signature or the hash. |
| Someone who controls only the GitHub account or repository | Can publish a release, but it has no valid signature, so no one installs it. They can only stop updates (deny of service) or show an old release, which the version check ignores. |
| Someone who controls the GitHub account **and** the signing secret | **Can push any program to every user. This is the one failure that is not covered.** Keep the secret in the repository secrets only, limit who can change the workflow and the tags, and rotate the key if in doubt (6.9). |
| Someone with write access to the program folder on the PC | Can replace the program directly; the updater adds no new risk. |
| Someone without your Windows account | Cannot read the resume file (DPAPI) and so cannot learn invites or rejoin a room with it. |
