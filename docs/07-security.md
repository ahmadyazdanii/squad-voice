# 7. Security

This document describes the security design of SquadVoice (protocol version 2): threat model, join flow, cryptography, hardening checklist, and known limits. Wire formats are in [02-protocol.md](02-protocol.md); the end-to-end design and its reasons are in [11-e2e-and-relay.md](11-e2e-and-relay.md).

## 7.1 Threat model

Everything a member sends (voice, share video and sound, music and its track data, names) is **sealed end to end**. The "forwarder" is the server part of the host's app (local mode) or the private relay program (relay mode); it receives packets and passes them on, and it holds no content key.

| Party | Can | Cannot |
|-------|-----|--------|
| **Host's forwarder** (the host's server part, or the private relay in relay mode) | See IP addresses, timing, sizes, who is in the room, who talks, shares or plays music when. Drop, delay or reorder packets. Admit or refuse transport sessions. | Read any content, name, track data or room state. Add a member or swap a member's key (the signed list decides). Impersonate the host. Turn a changed header into other content: it only makes the packet fail. |
| **Relay operator** (relay mode) | Everything the forwarder row lists, plus see connection times, member count and pseudonymous keys. Names only where the owner signed them into the registry or a guest pass (7.10). | Read any content, name, track data or room state. Become the owner (needs the owner's Ed25519 key). Forge a signed document. |
| **Host (as a person)** | Everything a member can, plus admit and remove members, sign the member list. | Read a share it is not watching. Read anything sent before it joined, or after it left. |
| **Member** | Read what is sent to the whole room (voice, music), and the shares it watches. | Read a share it does not watch. Read anything before it joined or after it was removed. |
| **Removed member** | Keep what it already received. | Read anything sent after the removal, even if packets are still forwarded to it. |
| **Strangers on the internet** | Send datagrams to the UDP port. | Get a reply or a session without a valid invite or membership. A stranger who knows the host key gets only two kinds of answer: for an Init of another version with a valid mac1, one 10-byte "update required" datagram; and, when the host is busy, for an Init with a valid mac1 and no cookie, one 34-byte cookie reply (2.5.3), which holds no session and is sent to the address the Init came from only. |
| **Holder of a leaked invite** | Knock until the invite is used, expired or revoked. | Get in without the host's approval (7.3). |
| **Network observers** | See packet sizes, timing and the host's IP address. | Read headers or content (the transport layer is encrypted too). |

Out of scope: malware on a participant's PC (see 7.6), hiding who talks when, denial of service by flooding.

## 7.2 Identity

- Each install has a long-term **device identity**: an **X25519** key (Noise static key, pairwise channels, and the forwarder's own key when hosting) and an **Ed25519** key (signs the device's announcements; the host's one signs the member list, registry and rules). Both are stored in `%AppData%\SquadVoice\identity.bin`, encrypted with **Windows DPAPI** (`CryptProtectData`, current user scope). A file from before the Ed25519 key existed is upgraded in place.
- A device proves that its two keys belong together with a **binding**: Ed25519 over `"squadvoice e2e v2 id"` plus the X25519 key, sent inside a Noise-authenticated message (the join request). The binding alone is no proof; the authenticated channel is.
- Members **pin the host** from the invite (or a saved room): the forwarder key, the host's Ed25519 key, the host's device key and the room ID. A saved room of version 1 pins only the device key; the host's Ed25519 key and room ID are learned over the channel to that key (HostHello) and saved, so the old room keeps its trust (02-protocol 2.12.5).
- The hosting user's member client uses the **device identity** for its end-to-end identity and a **fresh random keypair per run** only for its Noise session with its own forwarder. The forwarder's static key stays the device X25519 key, which saved rooms and invites pin.
- **No key is stored for content.** Sender keys and share keys exist in memory only, are made fresh on every process start, every member-list change and every share rotation, and are wiped after use.

## 7.3 Join flow

1. The host creates an invite and sends it privately to one friend.
2. The friend pastes the invite into SquadVoice.
3. After the transport handshake, the friend is in the **waiting room**: not in the member list, hears nothing, and voice packets are dropped. The friend opens a channel to the host (Noise IK, through the forwarder, which can only route it) and sends a **join request** with its identity and the name it asks for.
4. Both sides display the same **safety code**: 8 Crockford characters in the form `XXXX-XXXX`, the first 5 bytes of SHA-256(`"squadvoice sas2"` || host Ed25519 key || member Ed25519 key || member X25519 key). It depends only on device keys, so no forwarder can influence it.
5. The friends compare the safety code over another channel (a call or a message). A mismatch means interception or a stolen invite: the host denies.
6. The host chooses one of:
   - **Allow once**: lasts **until the person leaves** (Leave, closing the app, or not being back within the 2-minute reconnect window). A network drop or an update restart does not end it; after a leave the person needs a new invite and a new approval. During the run the person is pinned to the signing key it first showed.
   - **Allow and remember**: the device is stored in `members.json` on the host (X25519 key, Ed25519 key, name, date). Later joins need no invite and no approval.
   - **Deny**.
7. An invite with uses left is reserved to the waiting client key. A use is consumed when the host allows or denies.
8. After Allow, the host signs a new **member list** (epoch + 1) and sends it to every member over the pairwise channels. Every member makes new sender keys for the epoch and sends them to the others. The newcomer receives only keys made after it joined, so it cannot read what was sent before.

A device remembered by version 1 (no Ed25519 key known) is admitted without approval the first time it joins with version 2, shows its signing key inside its authenticated join request, and the key is saved (and pinned from then on).

Member management on the host:

- **Remove a remembered member**: removes the stored entry and disconnects the member.
- **Kick**: disconnects the client and bans its key until the server restarts. Kicking also forgets a remembered device. A new member list without the person is signed and every member makes new keys, which the removed person never gets.
- **Lock room**: no new sessions, except reconnects of people already admitted in this run.

Rejoin for clients:

- The client saves **rooms** (forwarder key, host Ed25519 key, host device key, room ID, candidates, label) for one-click rejoin as a member.
- If the host's IP address changed, a fresh invite updates the room. A remembered member is admitted without approval, and the invite is not consumed.

## 7.4 Cryptography

| Item | Value |
|------|-------|
| Transport handshake | `Noise_IKpsk2_25519_AESGCM_SHA256`, prologue `squadvoice/2`, client = initiator, host = responder |
| Pairwise channels | Noise `IK` (member to host) and `KK` (member to member), `25519_AESGCM_SHA256`, prologue `squadvoice/2 pair` + room ID; forward secret; explicit counters and a replay window |
| Content | AES-256-GCM; subkey = HKDF-SHA256(sender key, `"squadvoice e2e v2 content"` + stream + epoch + key ID); nonce = stream + 64-bit counter; the routing header is the additional data; 23 bytes of overhead, then the 64-byte signature (02-protocol.md 2.11.2; 87 bytes in all) |
| Signatures | Ed25519: member list (`"squadvoice e2e v2 roster"`), registry, rules, identity binding |
| Signatures on content | Ed25519, 64 bytes a packet, by the sender's device key, label `"squadvoice e2e v2 sig"`, over the stream type, the routing header and the packet fields and ciphertext. Verified with the key of the channel-proven member list, registry or guest pass entry, never a key from the packet |
| Library | `github.com/flynn/noise` v1.1.0; `golang.org/x/crypto`; the Go standard library (`crypto/hkdf`, `crypto/aes`, `crypto/ed25519`) |
| Properties | transport: mutual authentication, forward secrecy, encrypted client identity; content: confidentiality and integrity per sender key, replay protection, no cross-stream nonce reuse |

Other cryptographic elements:

- **mac1**: HMAC-SHA256 keyed by SHA-256(`"squadvoice mac1"` || host static public key). Checked first, in constant time, before any curve operation. See [02-protocol.md](02-protocol.md) 2.4.4. The same check lets a v2 host tell an app of another version to update with one small datagram, without any public-key work.
- **Invite ID**: first 8 bytes of SHA-256(`"squadvoice invite id"` || secret).
- **Safety code**: see 7.3.
- **Key lifetime**: a room sender key lasts one roster epoch (every join, leave, removal or restart of a member makes a new epoch, and every member makes a new key); a share key lasts until a watcher leaves. A replaced key stays usable for 5 s for packets in flight. Counters never repeat for a key and a key is never made twice; the process never reuses a sealer after a restart. The transport keys last one session.

## 7.5 Hardening checklist

Items to verify before a release:

- [ ] mac1 is checked before any X25519 operation, in constant time
- [ ] Strangers without the host public key receive no reply
- [ ] A rejected datagram produces no reply of any kind
- [ ] Handshake rate limits are enforced (per IP and global), for Inits with a valid mac2; Inits without one share a separate bucket
- [ ] Under load, an Init with a valid mac1 and no valid mac2 gets a cookie reply (2.5.3) and no curve work; the cookie is bound to the sender's address and port and changes every 2 minutes (the previous one stays valid)
- [ ] A repeated Init gets its cached Response only while its session is unconfirmed; once the session is confirmed, a repeat gets nothing
- [ ] Datagrams longer than 1200 bytes are dropped by their length. The receive loops read with a buffer that takes any size, so a stranger cannot stop a loop with an oversized datagram
- [ ] A session that moves to a new address gets no video, share sound or music until a Ping from that address echoes its new roaming token (2.9.7); a notice Pong is limited to 5 a second per session
- [ ] Unconfirmed session and waiting room limits are enforced
- [ ] Handshake crypto runs on a separate goroutine with a bounded queue
- [ ] Init timestamps are checked per client static key; stale or repeated timestamps are dropped
- [ ] Invites are single-use by default and expire; expired and revoked invites are rejected
- [ ] The UI copies the invite text and never displays it (it contains the host IP address)
- [ ] Identity private key is stored only in DPAPI-protected form
- [ ] The server sets the sender user ID; clients cannot impersonate each other, because every sealed content packet is signed by the sender's device key
- [ ] Voice rate limit (100 packets/s per user) and size limit (400-byte Opus, 487 sealed with the signature) are enforced
- [ ] The forwarder holds no content key: `internal/server` imports no crypto of the end-to-end layer (a test checks it), and a tap of everything it sees opens no voice, music, share or track data
- [ ] A non-watcher (the host included) cannot open a share; a former watcher cannot open frames after the key was replaced; a removed member cannot open what is sent after; a new member cannot open what was sent before
- [ ] A forwarder that swaps sender IDs or alters a header only makes packets fail
- [ ] Every sealed content packet is verified against the list or registry identity of the channel peer before the replay window moves; a packet that fails the signature never uses up a counter
- [ ] Pairwise parsers (`internal/e2e`) and the sealed-content parsers (`internal/proto/sealed.go`) are strict and covered by fuzz tests
- [ ] Every process start, epoch and share rotation makes new random keys; no key is written to disk
- [ ] Video limits are enforced: 1500 packets/s per sharer, 300 retransmissions/s per viewer, one keyframe request per second per stream, and at most two sharers
- [ ] Share sound limits are enforced: 100 packets/s per sharer (burst 50), 400 Opus bytes at most, nothing relayed from a non-sharer, a paused share, or another epoch; the new parsers are covered by the fuzz test
- [ ] Video fragment, frame, and picture size bounds are enforced (1064-byte fragments, 1024 per frame, pictures from 16 x 16 to 1920 x 1088)
- [ ] Opus is CBR at the selected quality (20, 28 or 40 kbps), so packet sizes do not reveal speech level (RFC 6562); packet sizes change only when adaptive FEC switches, which reveals network conditions only
- [ ] Voice gate hang time uses random exponential overhang per RFC 6562
- [ ] Names are sanitized as in 02-protocol.md 2.9.5, and appear only in the signed member list
- [ ] Every parser is bounds-checked and covered by fuzz tests
- [ ] Opus decoding is wrapped in `recover`
- [ ] The UDP port is open only while hosting
- [ ] The UPnP mapping is removed when the server stops
- [ ] STUN responses are accepted only with the matching transaction ID from the queried address
- [ ] No secrets in logs
- [ ] No accounts, telemetry, or third-party servers; STUN is used only to learn the public IP address
- [ ] `govulncheck ./...` passes before each release

## 7.6 Known limits

- **Metadata is visible to the forwarder, which is the host's own app.** It sees IP addresses, when someone talks, shares or plays music, packet sizes and timing, who is in the room. It cannot read content. Hiding this would need padding and cover traffic and is not planned.
- **The host can read what any member can**: voice and music (they go to the whole room), and a share it watches. It can no longer read a share it does not watch, or anything from before it joined or after it left.
- **Members cannot impersonate each other.** Each sealed content packet is signed by the sender's device key, and a receiver verifies it with the key of the member the pairwise channel proved. A member holding the room key can read a sender's packets, but cannot make packets that verify as that sender. What remains is the trust in the host for identities, below.
- **Trust in the host for identities.** Members trust the host's signed list for who is who. The safety code is how a host and a newcomer check each other once. A malicious host could add a member, but that member is then visible in the list to everyone.
- **What a member already received stays readable to it** after it is removed or leaves. A watcher who leaves keeps the frames it got.
- **A short overlap.** For up to 5 s the previous epoch's keys still open packets in flight; a removed member never gets a new key.
- **Participants see the host's IP address.** The invite contains the host's candidate addresses.
- **The echo reference is processed locally.** With echo cancellation active (03-audio-pipeline.md, 3.3.2), this PC reads a loopback of everything it plays (other members' voices, music, shared screen sound, the game). It is used in memory only: never stored and never sent. The output guard keeps the canceller from putting a copy of it into the voice that is sent.
- **Malware on a participant's PC is not protected against.**
- **Denial of service by flooding** a link is not prevented.
- **Unsigned executable.** Windows SmartScreen warns on first run. (The in-app updater does not rely on code signing: it verifies its own signature, section 7.9.)
- **Everyone must update to join.** Version 1 and version 2 apps cannot share a room; a v2 host answers an app of another version with "update required".
- **A cut-off member can stay on an old list.** In a relay room, a forwarder that cuts a member off from the owner and from every other honest member keeps it on an old list (2.15.7). It still gets no key for a device that the documents do not name.
- **A withheld registry is not prevented.** A forwarder that withholds the owner's newer registry keeps a member on an older one until that member meets the owner or someone who holds the newer registry (2.15.7). A withheld list, by contrast, is noticed within 2 s (2.15.1).

## 7.7 Screen sharing

Screen sharing runs inside the same encrypted session as voice, sealed end to end with a **share key**, and the host controls it the same way. The design is in [08-screen-share.md](08-screen-share.md) section 8.8.

Encryption and identity:

- Video uses the existing Noise session for the hop and is sealed with the sharer's share key (AES-256-GCM). It adds no ports or handshakes. The share key is made by the sharer and sent **only to the members who are watching**, over their pairwise channels (WatchRequest, ShareKey). The host and the forwarder cannot open a share they do not watch. When a watcher stops, is not heard from for 6 s, or leaves, the sharer makes a new key for those who remain and forces a keyframe, so the former watcher cannot open what follows.
- The server sets the sender's user ID on every video packet. A client cannot send video as another user.

Share sound:

- Share sound rides the same session and is sealed with the same share key as the video (payload types `0x10` and `0x11`). It adds nothing to the handshake and opens no port. The server sets the sharer's ID on every sound packet, and relays it only to the users who watch that share, never to the sharer.
- **Nothing is captured unless it is enabled.** The option "Share sound" is off by default. With it off, the sharer's PC opens no audio capture at all. With it on, the sound of the shared window's program is captured (a window share), or the sound of the whole computer without SquadVoice itself (a screen share, so that the voices of the room are not sent back). The status panel shows "Sound: On" while it is captured, and the roster shows a speaker next to the LIVE chip. A paused share sends no sound.
- The host can hear a share's sound only if it watches the share; it relays the sealed packets but holds no key for them (see 7.6).
- Limits: a sharer may send 100 sound packets per second, with bursts of 50. A packet has at most 400 Opus bytes. The server drops sound from users who are not sharing, from a paused share, from a share that did not announce sound in its ShareState, and with a stale stream epoch. The viewer decodes the sound of a share only while it watches it, and the Opus decoder recovers from corrupt packets.

Host control:

- The host chooses who may share: everyone, only the host, or nobody.
- The host can stop any share at any time. A user who is muted by the host cannot share.
- The server allows at most two sharers at a time.

Viewing is opt-in:

- The server sends a share only to users who chose to watch it. It never sends video to the sharer.
- A viewer decodes nothing until the user watches a share.

Decoder and parser bounds:

- A fragment is at most 1064 bytes, and a frame has at most 1024 fragments.
- The viewer holds at most 64 frames and 4 MiB of incomplete frames.
- Video size guard: before an access unit reaches the decoder, every sequence parameter set in it is checked. A picture larger than 1920 x 1088 or smaller than 16 x 16 (coded size included), a subset SPS, and an SPS that does not parse are refused. The access unit is counted as rejected, and the decoder is not rebuilt for it. An access unit is at most 4 MiB.
- The forwarder never parses H.264 (it cannot: the content is sealed). It checks only the clear headers and the bounds.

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

- The host relays the picture sealed, so it can see it only when it watches (see 7.6).
- Packet sizes and timing show that a share is running, as they do for voice.

## 7.8 Music player

The music player runs inside the same encrypted session as voice and share sound (payload types `0x12` to `0x18`). Audio, track data (title, artist, cover) and the application name are sealed with the player's **room key**, so every member of the room can listen and the forwarder cannot. It adds no ports or handshakes. The design is in [09-music-player.md](09-music-player.md).

- **Only the chosen app is captured, and nothing else.** The player picks one application; Windows process loopback then delivers only the sound of that process tree. The microphone, other apps and the system sounds are not part of it. With no music started, no capture is open.
- **Stop at any time.** The player stops it from the Music player card or the tray menu; closing the app ends the capture and so the music; leaving the room ends it. The server drops a stream that is not refreshed for 3 s.
- **Host control.** The host chooses who may play (everyone, only the host, nobody), can stop anyone's music at any time (the stop is sticky until the player's client acknowledges it), and a user muted by the host cannot play. At most one stream exists.
- **The server sets the player's ID** on every audio packet and every MusicInfo, so a client cannot play as another user. Audio and track data are accepted only from the owner of the stream with the current epoch.
- **Limits.** A player may send 100 audio packets per second (burst 50), 2 track text messages per second and 30 cover chunks per second; a listener may send 20 NACK messages per second and is repaired at most 150 frames per second. Opus payloads are at most 1000 bytes for music (320 kbit/s needs about 800; voice and share sound stay at 400). Texts (app name, title, artist) are sanitized like user names (no control, bidi or invisible characters, bounded length). A cover is at most 12 KB; the receiver checks its announced length, that it is a JPEG and that it is at most 512 x 512 before it is decoded for display, and the player re-encodes covers to 96 x 96 locally, with a decoder that refuses pictures of more than 16 million pixels.
- **Listening is local.** Deafened users and users who muted the Music player are not sent the audio. Volume and mute are kept on the listener's PC only.
- **Every member hears it** (it goes to the whole room); the forwarder only relays sealed packets. After a join the player seals the track data again with its new key, so the newcomer reads it within a few seconds.
- **Copyright.** The music is whatever the player's app plays. SquadVoice does not store or record it; the host relays it and keeps only the last 2.5 s in memory for repairs. Players are responsible for what they play and for the terms of the service they play it from.


## 7.9 Updates and the private relay

### Updates

The design is in [10-updates.md](10-updates.md). The checklist:

- **Signed, versioned, domain-separated manifest.** `update.json` is signed with Ed25519 over `"squadvoice-update-v1\n"` plus its exact bytes. The signature is verified before any field is read. The manifest must be byte-for-byte the canonical encoding.
- **Embedded keys, rotation list.** The public keys are in the executable (`internal/update/keys.go`). Any key of the list is accepted, so a key can be replaced without stranding old installs. A build without a key does not update.
- **Strict network rules.** HTTPS only; the first request only to `api.github.com` or `github.com`; every redirect hop only to `github.com`, `objects.githubusercontent.com` or `release-assets.githubusercontent.com`; at most 5 redirects; normal certificate checks; timeouts; size limits (16 KB manifest, 64-byte signature, 64 MB program). Asset URLs are rebuilt from the tag, not taken from the answer.
- **No downgrade, no replay.** The manifest version must be a stable version strictly greater than the running one, and the tag must match. An old signed manifest is therefore useless.
- **Hash and size bound to the signature.** The program is hashed while it downloads and again just before it is installed. It is renamed atomically, and rolled back if the new program does not start.
- **Self-test before swapping.** The new program must be a 64-bit Windows GUI executable and must answer `--update-selftest` with the expected version within 10 seconds.
- **User consent.** Nothing is restarted or installed without the user choosing it, and never automatically in a room. "After I leave" is also the user's choice.
- **Resume files.** DPAPI (current user) with a purpose string, 2 or 3 minute expiry, a random token on the command line, deleted before they are trusted, refused if corrupt, expired, from the future, for another kind or with a wrong token. Invite secrets exist only in this encrypted file. The host's file also carries the room ID, the epoch counter, the signed registry and rules and the signing keys of the people allowed once; **no content key is ever written**: after the restart every member makes new keys and a higher epoch. A banned or unapproved key is never admitted by a resume file (bans and removals are restored with it, and win over the "admitted" list).
- **The signing key lives only in a GitHub Actions secret** (`SQUADVOICE_UPDATE_KEY`). It is exposed only to the signing step of the **sign** job of a tag build. That job is a job of its own, on a fresh runner: the **build** job, which compiles the release, never sees the key, and the signing tool is compiled in an earlier step without the secret. The key is never printed, and the step fails when the secret is missing. Tags are created by admins only, point to `main` and cannot be moved (the build job checks that the tagged commit is on `main`).
- **No tracking.** The update check sends an ordinary HTTPS request with the `User-Agent` `SquadVoice/<version>`. No installation id or user name.

Threat notes:

| Attacker | Result |
|----------|--------|
| Network (Wi-Fi, ISP, a proxy with another certificate authority) | Cannot change an update: the certificate check fails, and a changed file fails the signature or the hash. |
| Someone who controls only the GitHub account or repository | Can publish a release, but it has no valid signature, so no one installs it. They can only stop updates (deny of service) or show an old release, which the version check ignores. |
| Someone who controls the GitHub account **and** the signing secret | **Can push any program to every user. This is the one failure that is not covered.** Keep the secret in the repository secrets only, limit who can change the workflow and the tags, and rotate the key if in doubt (6.9). |
| Someone with write access to the program folder on the PC | Can replace the program directly; the updater adds no new risk. |
| Someone without your Windows account | Cannot read the resume file (DPAPI) and so cannot learn invites or rejoin a room with it. |

### Private relay (`squadvoice-relay`)

The relay is documented in [12-relay.md](12-relay.md); its threat model is 11.3. Hardening checklist:

- [ ] Every Init needs a valid mac1 made with the relay's public key before any curve operation; mode member needs the owner's key, a registry entry or an active guest pass, mode invite needs a registered invite and a connected owner, mode claim needs an unexpired, unused claim code (a claim proof, 2.13.1). Anything else gets no reply. A test sends random packets, Inits without the key, Inits with the key and no credential, and a flood, and asserts that no byte comes back.
- [ ] Owner control messages (2.13.3) are accepted from the owner's admitted session only; every parser is strict and fuzzed; the relay answers a repeated sequence number from a bounded memory.
- [ ] Every signed document (registry, rules, guest pass, the claim binding) is verified with the owner's Ed25519 key stored at claim time and for the stored room ID; registry and rules versions never go back; the document is saved before it is used.
- [ ] The relay holds no content key: `internal/server` imports neither `internal/e2e` nor `internal/client` (enforced by a test), and the relay program uses `internal/e2e` only to verify public documents (enforced by a test).
- [ ] State: directory 0700, files 0600, written atomically; a damaged or inconsistent file stops the relay from starting and nothing is ever reset silently (tested for every file).
- [ ] The claim code is 80 bits, single use, valid 10 minutes, stored only as hashes, and rate limited like handshakes.
- [ ] Logs hold no names, keys, content or IP addresses (unless `--log-ips`).
- [ ] The Docker image runs as an unprivileged user and holds only the static binary. Its base images are pinned by digest, and the release workflow's actions are pinned by commit.
- [ ] `reset-owner` fails closed: while the relay has an owner, a claim file it cannot read closes the room (the relay cannot tell whether it was told to forget its owner). `reset-owner` waits up to 5 s for a running relay to confirm that it has no owner, and exits with code 3 and a warning if it does not.
- [ ] The relay binary is built in the build job of the release workflow, listed in `SHA256SUMS.txt` and covered by a build provenance attestation (12.3). A checksum from the same release page does not help if that page is compromised; the attestation does not depend on it.

Known limits specific to the relay: the owner's invites are stored on the relay (they only open the waiting room); bans from a kick last until the relay restarts; a relay operator sees metadata (11.3); handshake attempts by someone who has the relay address are bounded by the handshake limits, not free of cost.

## 7.10 The app on a relay and the room without its owner (phase 4)

The rules are in [02-protocol.md](02-protocol.md) section 2.15; the reasons in 11.7.1. Hardening checklist:

- [ ] While the owner is away a member takes **no key, name or membership from the forwarder**. Who is who comes from the static key a Noise handshake proved, looked up in the newest owner-signed registry (with the switch "can join without the owner" on) or in an owner-signed guest pass. A device that no document of the owner names is sent no key and nothing it sends is played (tests: an invented member, a forwarder that is itself a peer, a device with no pass).
- [ ] The forwarder can only make things fail: a swapped user ID selects another member's key and the packet does not open; a hint (Intro) for a key the peer does not hold makes the handshake fail; a replay of any old datagram is refused by the replay windows and by the version of the documents.
- [ ] Documents (registry, rules, guest pass, relay move) are verified by the owner's signature, the room and a strictly newer version, whoever sent them, and only newer versions are verified (a cheap check first). A member never goes back to an older registry or rules.
- [ ] The owner ends the pass of a guest it kicks **before** it kicks it (the registry that lists it is pushed first), and ends that of a guest that leaves or that stayed away; every holder of the registry refuses the pass, so a kicked guest cannot come back through a malicious forwarder, to later members, restarted members or the owner's own app (tests).
- [ ] The old key stops sealing at the latest one second after the first waiting key was announced; a key is made at once when nobody is left to announce it to (tests, also with a forwarder that keeps routing to the removed person).
- [ ] Keys: every key is a fresh random 32 byte secret with a fresh sealer; the epoch of a key made while the owner is away has the top bit set and a counter of the member that is never reused in a run; a key is never stored; a key that replaces another across the two epoch spaces keeps the old one for 5 seconds only; a peer that is no longer verified gets the next key never and its key wiped at once, and the next key seals at once (tests with the key fingerprints across both transitions, an update restart, a relay restart).
- [ ] A removed member (the owner's registry no longer holds it, its switch is off, its guest pass ended) reads nothing sealed after the members learned it, even if the forwarder keeps routing to it (test).
- [ ] The owner's app removes a kicked remembered member from the registry before it asks the relay to kick it, so the removal survives a restart of the relay. "Allow and remember" pushes the registry to the relay before it decides.
- [ ] No secret is stored by the relay support: `relays.json` holds the relay address, the room ID and a label (and the signed RelayMove); the claim code is never kept; no key of the content layer is written anywhere; the registry, rules and the guest's own pass saved with a room are public signed documents.
- [ ] A guest pass carries an issue number, and the registry's minimum kills every pass with a lower number for good, so a pass cannot come back when the list of ended IDs is cut. A damaged or missing passes file of the owner means that no pass ever issued is alive (2.14).
- [ ] While the owner is present, a member that accepts a newer registry which drops a listed person waits 2 s for the owner's new list and then works as if the owner were away. Only the owner's signed registry counts as evidence for this wait, so a forwarder or another member cannot start it with a fake epoch (2.15.1).
- [ ] A device that a member may not give a key any more gets a new key at most once a second, and never a key it made before it lost its state (2.12.3, 2.15.5).

Known limits of the room without its owner (in addition to 11.11): a person allowed once is sent the registry (so that it can tell the remembered members from strangers while the owner is away), so it learns the names and keys of every remembered member, also of those who are not there; the names a relay operator can read are the ones the owner signed into the registry and into the pass of a guest (the pass is sent to the relay when the owner allows once); a member that never met the owner or anybody with a newer registry keeps trusting the one it saved; a guest that vanishes without saying so (a crash) keeps its pass until the owner's app gives up on it (3 minutes after the relay stopped listing it) and signs it into the registry, so until a member gets that registry a forwarder that readmits it can keep it talking to that member; a kicked guest is listed at once; the first key after the owner returns or leaves is announced 250 ms before it seals, so a newcomer hears a member 250 ms later; a forwarder that tells members "no owner" while the owner is present moves them to the away rules until the owner's next member list (any join or leave).

## 7.11 Opening a port on the router (phase 5)

Applies to a room hosted on this PC (the code is in `internal/nat`, with the setting in `internal/engine/portmap.go`). Checklist:

- [ ] **Permission first.** The setting `portMapping` in `config.json` is empty (not asked), `on` or `off`. Nothing is sent to the router, neither a UPnP search nor a PCP or NAT-PMP packet, unless it is `on`. Not asked counts as off, also after an update restart, which never waits for a question. Existing users start as not asked. STUN is separate: it is a request to a public STUN server for the address it sees, and does not touch the router. Tests start the server with the permission not given and assert that no gateway lookup, search or packet happens.
- [ ] **Switching works while hosting.** Off removes our mapping and stops talking to the router; on starts the search, without touching the room.
- [ ] **Only our own mapping is ever changed.** Before adding a UPnP mapping the app asks the router who holds the external port (`GetSpecificPortMappingEntry`). Free (error 714) or already ours (the same internal address and port): go on. Held by another device: it is never overwritten; the next port is tried. A router that cannot answer the question: the app goes on and treats error 718 (conflict) as "taken". Deleting does the same check first. PCP and NAT-PMP keep mappings per client (a PCP mapping is tied to a random nonce); the app deletes only with its own nonce, or, for NAT-PMP, the mapping of its own address and port.
- [ ] **A permanent lease is a last resort.** A lease of 0 is requested only after the router answered error 725 (OnlyPermanentLeasesSupported). Every other error is returned and not worked around.
- [ ] **No personal data in the router.** The mapping description is `SquadVoice`.
- [ ] **PCP and NAT-PMP packets** go only to the default gateway, UDP 5351. PCP uses a random 96-bit nonce; an answer counts only if it comes from the gateway's address and port, with our nonce, protocol and internal port (NAT-PMP: the opcode and internal port). Lengths are checked strictly and the parsers are fuzzed. The lifetime the gateway gives is respected. Only one mapping is ever kept: PCP is tried first, then NAT-PMP, then UPnP (whose search runs at the same time but maps nothing unless the others failed). On stop the mapping is deleted (lifetime 0).
- [ ] **A record of what was mapped** is kept in `portmap.json` in the data folder (mode 0600, written atomically): the method, the gateway (UPnP control URL, or the gateway address), the protocol, the external and internal port, the internal address, whether the lease is permanent, the PCP nonce and the time. The record is written before the request and removed after the router confirmed the delete. It holds addresses of the local network, and never a claim code or a key of the content layer. At the next start with the permission on, or when the user switches it off, a leftover mapping is removed, in the background and within a bounded time, only if the router says it still points to an address this PC has now; a mapping of another device is never touched, and one that cannot be checked is not deleted blindly (it ends with its lease; the record of a permanent one is kept, so that a later start can try again). With nothing recorded nothing is sent. A record whose router is not found stays for up to 30 days.
- [ ] **UPnP HTTP rules** (`internal/nat/upnp_http.go`). Every UPnP request goes through one client that reaches only an address on this PC's own networks: a private IPv4 or link-local IPv4 address, or a link-local or unique-local IPv6 address, on a network an adapter of this PC is attached to, and never this PC's own address. Only `http`; the host must be an IP literal, so no name is looked up; no proxy, no keep-alive, and redirects are refused. A response is capped at 256 KiB (a cut-off body is an error, not a short document) and the headers at 32 KiB. A service's control URL must be on the same host as its device description.
- [ ] **Candidates.** A search for devices waits at most 6 s. At most 4 gateways are tried, those on the default gateway's address first.
- [ ] **Time limits.** One UPnP request waits at most 3 s, and a whole mapping at most 20 s. Failed renewals are retried after 1, 2 and 5 minutes.
- [ ] **Lease clamp.** The lease asked for is one hour. A renewal waits half of the lease the router grants, and at least 30 s, however short that lease is.
- [ ] **Records kept on silence.** When a PCP or NAT-PMP cleanup gets no answer, the record is kept for as long as a lease can last, because the request may have arrived and only the answer been lost. After that it is dropped, since the mapping is gone in any case.
- [ ] **Permanent leftovers.** A permanent UPnP mapping never ends by itself, so its record is kept until it is checked (a record whose router is not found is kept for at most 30 days). A leftover that points at an address this PC has now is deleted. A leftover whose address is no longer this PC's is only dropped from the record, unless it is permanent and carries our description: then it is deleted too, so that another device is not kept open for good. A leftover that cannot be checked is never deleted blindly; a temporary one ends with its lease.
- [ ] **A failure is reported, not hidden.** A failed renewal is retried after 1, 2 and 5 minutes; when the lease has run out the status is "lost", the warning shows in the host panel and the search starts again (so a router that restarted is repaired).
- [ ] **No address in logs or messages.** The status text for a failure is a short sentence without addresses; the log says only the method and a reason.
- [ ] **CGNAT and VPN detection** compares the router's own external address with the one STUN sees and sends nothing new to anyone: a private or shared (100.64.0.0/10) router address is CGNAT or a second router; a public one that differs from the STUN address is a VPN (or a second router).

Known limits: a router can ignore all three protocols (then the user forwards the port by hand); a mapping that could not be confirmed deleted (the PC lost power) stays until its lease ends or the next start removes it.

## 7.12 What the screens say (phase 5)

The choice of where to host says only what is true: on this PC guests see your IP address; on a relay the relay operator sees who is connected and when, and their IP addresses, but not what is said, shared or written (7.9, 11.3). The relay address (it contains the relay's IP address) is shown masked, is never put in a toast, a log or a message, and the claim code leaves its field when **Claim** is pressed and is never kept.

## 7.13 Security review (phase 6, December 2026)

Phase 6 is a security review of phases 1 to 5 (the roadmap in 11.12). It was made in three separate reviews, one for each area (end-to-end authority; the forwarder and the relay; the client's outer edges: router port, updater, media, names), each against all attackers of 7.1. Every finding was checked against the code and fixed, except the accepted ones below:

| Severity | Found | Fixed |
|----------|-------|-------|
| High | 1 in the end-to-end authority (which channel a member list may come from, 2.12) | yes |
| High | 1 in the receive loops (a stranger's datagram could stop a loop, 7.5) | yes |
| Medium | 9 (replay after a forced new channel, a withheld list, passes of an earlier run, a saved room that went back; `reset-owner` as root, handshake lockout, invites in a locked room; UPnP requests aimed elsewhere, endless gateways) | yes |
| Low | 16 | yes, except the first accepted item about recorded Inits below |

The work also found a fault that was no attack: after the host restarted, a guest that came back before the host's own client could take another member's channel for the host's and never get into the room (2.12).

What stays accepted (the known limits, with their sections):

- **No outside review.** No independent external review was made (11.12).
- **A recorded Init may get one answer after a relay restart.** A restart empties the table of Init timestamps, so a recorded Init with a valid mac1 and an approved key gets one 62-byte Response to its source. That session is unconfirmed and no session comes of it: nobody can send a valid Data packet without the transport keys, so it expires after 5 s.
- **Flooding a link** is not prevented (7.6).
- **Metadata** is visible to the forwarder and to a relay operator (7.6, 11.3).
- **A member cut off from the owner** can stay on an old list (2.15.7, 7.6).

## 7.14 Several rooms on one relay (design in 14)

A relay can hold several rooms (14, phase 6). Each room has its own key, members, invites and rules, and the rules that keep them apart are I1 to I7 in [14-rooms.md](14-rooms.md#143-what-rooms-share-and-how-it-is-kept-from-leaking). In short: a message for one room gets no answer from another room, an invite or approval of one room is refused in another, and a flood or a full bandwidth in one room does not disconnect people in another. The rooms share the socket, the server and the bandwidth, and 14.3 says how each of them is kept from leaking. The limits (14.3, "What isolation cannot hide"):

- All rooms of a relay have the same IP address and port.
- The owner's identity key is the same in all rooms, so a person invited to two rooms can see that one owner runs both.
- Someone who is in two rooms can be recognised by others who are in both.
- The relay's operator sees all rooms, as pseudonymous keys.

Someone who has a room's key but is not a member of that room may still get a cookie reply or an "update required" answer, because the room's key is still served (14.9). This section describes the design. The review in 7.13 covers phases 1 to 5 only.
