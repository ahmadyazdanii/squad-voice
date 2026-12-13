# 2. Protocol v1 and Invite Code

## 2.1 General rules

- One UDP port. Default: **7788**.
- All multi-byte integers are **big endian**.
- The first byte of every datagram is the message type.
- Datagrams never exceed **1200 bytes**.
- Any datagram that fails authentication is dropped silently, with no error reply. This prevents amplification.

## 2.2 Cryptographic primitives

| Purpose | Primitive |
|---------|-----------|
| Long-term identity and ephemeral keys | X25519 |
| Handshake | Noise `Noise_IKpsk2_25519_AESGCM_SHA256`, via `github.com/flynn/noise` v1.1.0 |
| Transport AEAD | AES-256-GCM, 12-byte nonce, 16-byte tag |
| Hashing | SHA-256 |
| MAC | HMAC-SHA256 |
| Invite and identity protection | Crockford base32 encoding; Windows DPAPI for the identity file |

The handshake is performed by the Noise library. No key agreement is hand-written.

Noise prologue: the ASCII string `squadvoice/1`.

"Sealed" below means AES-256-GCM encryption as performed inside Noise. Sealed fields carry ciphertext followed by the 16-byte tag.

## 2.3 Message types

| Type | Name | Direction | Notes |
|------|------|-----------|-------|
| `0x01` | Init | client to server | Noise message 1, plus mac1 |
| `0x02` | Response | server to client | Noise message 2 |
| `0x10` | Data | both | session-encrypted datagram |

Payload message types inside Data are listed in section 2.9.2.

## 2.4 Init (0x01)

Client is the Noise initiator. The client pins the host static public key from the invite (or from its saved room).

### 2.4.1 Wire layout (164 bytes)

| Offset | Size | Field | Notes |
|--------|------|-------|-------|
| 0 | 1 | type | `0x01` |
| 1 | 1 | version | `1` |
| 2 | 146 | Noise message 1 | see 2.4.2 |
| 148 | 16 | mac1 | see 2.4.3 |

### 2.4.2 Noise message 1 (146 bytes)

| Offset in message | Size | Content |
|-------------------|------|---------|
| 0 | 32 | client ephemeral public key `e`, plain |
| 32 | 48 | client static public key `s`, encrypted (32 + 16 tag) |
| 80 | 66 | payload, encrypted (50 + 16 tag) |

### 2.4.3 Init payload (50 bytes, fixed size)

| Field | Size | Notes |
|-------|------|-------|
| timestamp | 8 (u64) | Unix time, milliseconds |
| mode | 1 (u8) | `0` = member, `1` = invite |
| invite ID | 8 | zeros if mode is member |
| name length | 1 (u8) | |
| name | 32 | UTF-8, zero-padded to 32 bytes |

### 2.4.4 mac1

- mac1 = first 16 bytes of HMAC-SHA256(key, data), where:
  - key = SHA-256(`"squadvoice mac1"` || host static public key)
  - data = all bytes of the datagram before mac1 (bytes 0 to 147)
- mac1 is checked **first**, in constant time, before any curve operation.
- A datagram with an invalid mac1 is dropped silently. Strangers without the host public key cannot make the host perform public-key work or receive a reply.

## 2.5 Response (0x02)

Sent only after the server accepts the Init.

### 2.5.1 Wire layout (62 bytes)

| Offset | Size | Field | Notes |
|--------|------|-------|-------|
| 0 | 1 | type | `0x02` |
| 1 | 8 | first 8 bytes of the client ephemeral public key | echo, for matching |
| 9 | 53 | Noise message 2 | server ephemeral `e` (32), encrypted payload (5 + 16 tag) |

Response payload (5 bytes):

| Field | Size | Notes |
|-------|------|-------|
| session ID | 4 (u32) | |
| user ID | 1 (u8) | |

The Response is smaller than the Init, so the handshake does not amplify traffic.

## 2.6 PSK selection

The Noise `psk2` pattern uses a 32-byte PSK chosen by the server from the Init:

| Mode | PSK | Accepted when |
|------|-----|---------------|
| invite (1) | the invite's 32-byte secret, found by invite ID | the invite exists, is not expired, has uses left, and is not revoked |
| member (0) | 32 zero bytes | the client's static public key is a remembered member, was admitted during this server run (Allow once), or is the host key. After a server restart an Allow-once client needs a new invite |

Any other case is dropped silently.

Client-side result: if no Response arrives within **5 s**, the client reports that the host is unreachable or the invite is expired, used up, or revoked.

## 2.7 Timestamps and retransmits

- The server stores the greatest Init timestamp seen for each client static public key.
Checks, in order:

1. An exact retransmit (byte-identical Init) receives the cached Response.
2. An Init whose timestamp is **lower than or equal to** the stored value is dropped.

- Timestamps are stored only for Inits that pass authorization (valid invite or approved member), so the table stays bounded.
- The client retransmits a byte-identical Init every **250 ms**.

## 2.8 Session rules and limits

- A session is **unconfirmed** until its first valid Data packet. An unconfirmed session has a **5 s** lifetime and is not visible in the roster or to other users.
- A confirmed session replaces an older session with the same client static public key.
- Banned keys (kicked clients) cannot establish a session until the server restarts.

| Limit | Value |
|-------|-------|
| Handshakes per source IP | 5/s, burst 10 |
| Handshakes, global | 50/s |
| Unconfirmed sessions | 8 maximum |
| Waiting room | 4 maximum |
| Waiting per static key | 1 maximum |
| Waiting room timeout | 2 min |

Handshake cryptography runs on a separate goroutine with a bounded queue, so a handshake flood cannot delay voice traffic.

## 2.9 Data (0x10)

### 2.9.1 Wire layout

| Offset | Size | Field | Notes |
|--------|------|-------|-------|
| 0 | 1 | type | `0x10` |
| 1 | 4 | session ID | u32 |
| 5 | 4 | counter | u32 |
| 9 | payload + 16 | sealed payload | ciphertext followed by 16-byte tag |

- Nonce = 4 zero bytes, followed by the u32 wire counter zero-extended to 8 bytes big endian (12 bytes total).
- AAD = first 9 bytes of the datagram.
- Counter starts at **1**, independently per direction. When the counter reaches its maximum value, the session ends.
- Replay check: **1024-entry** sliding window, evaluated after authentication.
- Roaming: if a valid packet with the highest counter so far arrives from a new address, the server adopts that address. Roaming happens only after authentication.
- Maximum sealed payload plaintext: 1200 - 9 - 16 = **1175 bytes**.
- Transport keys are the two Noise split keys (AES-256-GCM), one per direction.

### 2.9.2 Payload message types

The first byte of the decrypted payload is the message type.

| Value | Name | Direction |
|-------|------|-----------|
| `0x01` | Voice | client to server |
| `0x02` | Voice | server to client |
| `0x03` | Ping | client to server |
| `0x04` | Pong | server to client |
| `0x05` | Roster | server to client |
| `0x06` | Bye | both |
| `0x07` | Status | server to client |
| `0x08` | LinkStats | server to client |
| `0x09` | Caps | server to client |
| `0x0A` | ShareState | client to server |
| `0x0B` | Watch | client to server |
| `0x0C` | VideoC2S | client to server |
| `0x0D` | VideoS2C | server to client |
| `0x0E` | ViewerFeedback | client to server |
| `0x0F` | SharerFeedback | server to client |
| `0x10` | ShareAudioC2S | client to server |
| `0x11` | ShareAudioS2C | server to client |
| `0x12` | MusicState | client to server |
| `0x13` | MusicInfo | server to client |
| `0x14` | MusicMeta | client to server |
| `0x15` | MusicMetaS2C | server to client |
| `0x16` | MusicAudioC2S | client to server |
| `0x17` | MusicAudioS2C | server to client |
| `0x18` | MusicNack | both |
| `0x19` | HostRestarting | S->C |

Types `0x09` to `0x0F` are screen sharing. They were added after v1.1.0, and older peers ignore them. Types `0x10` and `0x11` carry the sound of a share and were added after v1.2.0; older peers ignore them too (the payload type is a different namespace from the datagram type `0x10` of section 2.3). The design is in [08-screen-share.md](08-screen-share.md).

Types `0x12` to `0x18` are the music player, added after share sound; older peers ignore them. The design is in [09-music-player.md](09-music-player.md).

#### Voice c2s (0x01)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x01` |
| seq | 2 (u16) | frame sequence number |
| flags | 1 | bit 0 = last frame of talkspurt |
| Opus bytes | N | CBR. At the selected quality, 50, 70 or 100 bytes per 20 ms frame (20, 28 or 40 kbps). While in-band FEC is on, the bitrate is 24, 32 or 40 kbps for Low, Medium or High (60, 80 or 100 bytes). Packet sizes change only when FEC switches on or off |

Datagram size: 29 + N bytes (129 bytes for a 100-byte Opus packet).

#### Voice s2c (0x02)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x02` |
| user ID | 1 (u8) | set by the server from the sender's session; not taken from the client |
| seq | 2 (u16) | |
| flags | 1 | bit 0 = last frame of talkspurt |
| Opus bytes | N | |

Datagram size: 30 + N bytes (130 bytes for a 100-byte Opus packet).

#### Ping c2s (0x03)

Sent every **1 s**, and immediately when state changes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x03` |
| client timestamp | 8 (u64) | milliseconds |
| state flags | 1 | bit 0 = muted, bit 1 = deafened, bit 2 = the received-loss byte is downlink loss measured from the packet counters, bit 3 = this client listens to the music player (it understands the music messages and has not muted the Music player) |
| last RTT | 2 (u16) | milliseconds |
| received loss | 1 (u8) | percent. Downlink loss when state flags bit 2 is set |

Payload size: 13 bytes.

Loss measurement: each receiver measures loss from the AEAD packet counter over a 15 s window and reports it only after at least 10 expected packets. Late or reordered packets are not loss.

#### Pong s2c (0x04)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x04` |
| echoed timestamp | 8 (u64) | copy of the Ping timestamp |

Payload size: 9 bytes.

#### Roster s2c (0x05)

Full snapshot. Sent at once on a real change, every **3 s** if only ping or loss changed, and every **5 s** otherwise. Clients ignore revisions older than the one they hold.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x05` |
| revision | 4 (u32) | |
| count | 1 (u8) | number of user entries that follow |

Per user entry (repeated `count` times):

| Field | Size | Notes |
|-------|------|-------|
| user ID | 1 (u8) | |
| flags | 1 | bit 0 = muted, bit 1 = deafened, bit 2 = server-muted, bit 3 = host, bit 4 = sharing the screen, bit 5 = share paused, bit 6 = watching at least one share, bit 7 = that user's share carries sound. Bits 4 to 6 were added with screen sharing and bit 7 with share sound; older clients ignore them |
| ping | 2 (u16) | milliseconds |
| loss | 1 (u8) | percent. That user's own connection: the larger of the uplink loss measured by the server and the downlink loss reported by the client (only if Ping state flags bit 2 is set) |
| name length | 1 (u8) | |
| name | N | UTF-8 |

#### Status s2c (0x07)

Sent every **1 s** while the client is waiting, and immediately on change.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x07` |
| status | 1 (u8) | `0` waiting, `1` admitted, `2` denied, `3` full, `4` locked |

Payload size: 2 bytes.

#### LinkStats s2c (0x08)

Sent every **3 s** to each admitted user.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x08` |
| uplink loss | 1 (u8) | percent measured by the server; `255` = unknown |
| uplink jitter | 2 (u16) | milliseconds |

Payload size: 4 bytes. Clients ignore unknown payload types, so v1.0.0 clients are unaffected.

#### Bye (0x06)

Sent in either direction, **3 times**.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x06` |
| reason | 1 (u8) | `0` leave, `1` kicked, `2` host closed, `3` denied |

Payload size: 2 bytes. Denied and kicked clients do not reconnect automatically.

#### Caps s2c (0x09)

Sent after every roster send to that user, and at once when that user's permission to share changes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x09` |
| caps | 4 (u32) | Bit 0: the server supports screen sharing. Bit 1: this user may start a share now |
| reason | 1 (u8) | Why bit 1 is clear: `0` ok, `1` not allowed by host policy, `2` room busy (two sharers already), `3` stopped by host (until the user sends an inactive ShareState), `4` server-muted |

Payload size: 6 bytes. A client that never receives Caps treats screen sharing as unsupported. This is the case for an old server.

The music player uses the upper bits of `caps`, so the message keeps its 6 bytes and old clients read only the lower bits: bit 8 the server supports the music player, bit 9 this user may start music now, bits 10 to 12 the reason bit 9 is clear (`0` ok, `1` not allowed by host policy, `2` somebody else already plays, `3` stopped by host until the user sends an inactive MusicState, `4` server-muted). A host from before the music player never sets bit 8, and the client then disables the music action.

#### ShareState c2s (0x0A)

Sent every **1 s** while sharing, and at once on any change. When sharing stops, it is sent **3 times** with flags 0.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0A` |
| flags | 1 | Bit 0: active. Bit 1: paused. Bit 2: the share carries sound (ShareAudioC2S follows). Older servers and clients ignore bit 2; the payload length stays exactly 9, which older servers insist on |
| stream | 1 (u8) | Stream epoch, chosen by the sharer. Changes on every share start and every encoder restart. Video of other epochs is dropped |
| width | 2 (u16) | Encoded width. Even, 16 to 1920 |
| height | 2 (u16) | Encoded height. Even, 16 to 1088 |
| fps | 1 (u8) | Target frame rate, 1 to 30 |
| quality | 1 (u8) | `0` auto, `1` low, `2` medium, `3` high. Informative only |

Payload size: 9 bytes. Out-of-range width, height, or fps values are ignored. A share expires **3 s** after its last active ShareState. Only admitted users who are not server-muted may share, and at most **2** users share at once.

#### Watch c2s (0x0B)

Sent every **1 s** while watching.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0B` |
| sharer | 1 (u8) | User ID of the sharer |
| on | 1 (u8) | `1` watch, `0` stop. Other values are malformed |

Payload size: 3 bytes. A watch expires **3 s** after its last refresh. Watching yourself, or a user who is not sharing, is ignored.

#### VideoC2S (0x0C)

Sent by the sharer. One fragment of one encoded H.264 access unit (Annex B).

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0C` |
| stream | 1 (u8) | Stream epoch |
| seq | 2 (u16) | Per-stream packet sequence number. Wraps |
| frame | 2 (u16) | Per-stream frame number. Wraps |
| frag | 2 (u16) | Index of this fragment in the frame |
| frags | 2 (u16) | Fragments in the frame, 1 to 1024. `frag < frags` |
| flags | 1 | Bit 0: keyframe (set on every fragment of an IDR frame). Bit 1: retransmit (a repair copy) |
| ts | 4 (u32) | Sharer capture time in ms (mod 2^32). Used for playout and latency statistics |
| data | 1 to 1100 | Annex-B H.264 bytes |

Payload size: 15 + N bytes, N from 1 to 1100.

#### VideoS2C (0x0D)

Sent by the server to each watcher of the share. The same as VideoC2S, with one extra field after the message type.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0D` |
| sharer | 1 (u8) | Set by the server from the session. Never taken from the client |
| stream through data | as VideoC2S | Same layout as VideoC2S |

Payload size: 16 + N bytes, N from 1 to 1100. The largest is 1116 bytes, which fits the 1175-byte plaintext limit in section 2.9.1.

#### ShareAudioC2S (0x10)

One 20 ms frame of the sound of a share, from the sharer to the server. Stereo Opus, 48 kHz, application AUDIO, constrained VBR at about 96 kbit/s (64 kbit/s while the video rate control is low), in-band FEC on.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x10` |
| stream | 1 (u8) | The stream epoch of the share, the same as in its ShareState and video. Sound of any other epoch is dropped |
| seq | 2 (u16) | Counts the frames actually sent. It does not advance while the sender is in DTX, so a pause is not a loss |
| ts | 4 (u32) | Capture time in ms, on the same clock as the `ts` of the video fragments of the share |
| flags | 1 | Bit 0: DTX. The last frame before a pause, sent after about 1 s of digital silence. Nothing is sent until sound returns |
| opus | 1 to 400 | One Opus packet |

Payload size: 9 + N bytes, N from 1 to 400. There is no retransmission: a viewer conceals loss with Opus FEC and PLC.

#### ShareAudioS2C (0x11)

Sent by the server to each watcher of the share. The same as ShareAudioC2S, with the sharer after the message type.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x11` |
| sharer | 1 (u8) | Set by the server from the session. Never taken from the client |
| stream through opus | as ShareAudioC2S | Same layout as ShareAudioC2S |

Payload size: 10 + N bytes. The largest is 410 bytes.

#### ViewerFeedback c2s (0x0E)

Sent every **500 ms** while watching. Also sent at once when there are new NACKs or a keyframe request, but no more often than every 20 ms.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0E` |
| sharer | 1 (u8) | The sharer of the stream |
| stream | 1 (u8) | Stream epoch |
| flags | 1 | Bit 0: keyframe request |
| loss | 1 (u8) | Percent of this stream's packets lost before repair, over the last 2 s. `255` = unknown |
| recvKbps | 2 (u16) | Received video rate |
| n | 1 (u8) | Number of NACKed sequence numbers. At most 64 |
| seq | 2 (u16) x n | NACKed sequence numbers |

Payload size: 8 + 2n bytes.

#### SharerFeedback s2c (0x0F)

Sent every **500 ms** to an active sharer. Also sent at once for keyframe requests or NACKs.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0F` |
| stream | 1 (u8) | Stream epoch |
| flags | 1 | Bit 0: send a keyframe now |
| viewers | 1 (u8) | Current watcher count |
| worstLoss | 1 (u8) | The larger of the uplink loss measured by the server and the loss the viewers report. `255` = unknown |
| budgetKbps | 2 (u16) | Highest bitrate the host can relay to each viewer (host upload limit divided by viewers). `0` = no limit |
| n | 1 (u8) | Number of uplink NACKs. At most 64 |
| seq | 2 (u16) x n | Sequence numbers the server did not get from the sharer |

Payload size: 8 + 2n bytes.

#### MusicState c2s (0x12)

Sent by the player every second while music plays, and three times when it stops.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x12` |
| flags | 1 | bit 0 = active (a stop is a state without it) |
| epoch | 1 (u8) | stream epoch of this run; audio and track data of any other epoch are dropped |
| quality | 1 (u8) | `0` low (96 kbit/s), `1` normal (128), `2` high (320). Informative |
| app name length | 1 | at most 32 |
| app name | N | UTF-8, sanitized like user names |

The server creates the stream from an accepted active state and ends it when no state arrives for 3 s. A refused state (policy, busy, muted, stopped by host) is answered with Caps.

#### MusicInfo s2c (0x13)

Sent to every admitted user when something changes, every 2 s while music plays, and three times when it ends. A client treats 6 s without one as the end.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x13` |
| flags | 1 | bit 0 = music plays; otherwise the rest is ignored |
| player | 1 (u8) | user ID, set by the server |
| epoch | 1 | |
| quality | 1 | as MusicState |
| app name length, app name | 1 + N | as MusicState |

#### MusicMeta c2s (0x14) and MusicMetaS2C (0x15)

The track text and the album art. The S2C form is the same layout with type `0x15`; the server relays it to everyone but the player, after checking the epoch.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x14` or `0x15` |
| epoch | 1 | |
| version | 1 (u8) | counts the tracks of a run; art chunks belong to the text of the same version |
| kind | 1 | `0` text, `1` art chunk |

Kind `0`: title length (1) and title (at most 96 bytes), artist length (1) and artist (at most 64), art chunk count (1), art length (u16, at most 12288; both `0` for no art). Texts are sanitized on parse. Kind `1`: chunk index (1), chunk count (1), data (1 to 1000 bytes). The art is a JPEG of at most 12 KB, 96 x 96; the receiver checks its length and header before showing it.

Limits: 2 text messages per second (burst 4) and 30 art chunks per second per player.

#### MusicAudioC2S (0x16)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x16` |
| epoch | 1 (u8) | |
| seq | 2 (u16) | frames actually sent; does not advance during DTX |
| timestamp | 4 (u32) | ms since the player started the stream |
| flags | 1 | bit 0 = DTX: the last frame before a pause of the sound |
| Opus bytes | N | 1 to 1000, stereo, 20 ms |

Payload size: 9 + N bytes, at most 1009. The music limit is larger than the 400 bytes of voice and share sound because a frame at 320 kbit/s is about 800 bytes (constrained VBR; the encoder is given a 1000-byte buffer, so a packet never exceeds it). The largest sealed datagram (S2C) is 1010 + 9 + 16 = 1035 bytes, inside the 1200-byte limit.

#### MusicAudioS2C (0x17)

As MusicAudioC2S with the player's user ID after the message type (set by the server). Payload size: 10 + N bytes, at most 1010.

#### MusicNack (0x18)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x18` |
| epoch | 1 | |
| count | 1 | 1 to 32 (0 is accepted and means nothing) |
| sequence numbers | 2 each | u16 |

From a listener to the server: the server answers each number it still has (the last 128 frames of the stream) as a MusicAudioS2C to that listener only. From the server to the player: frames the uplink did not deliver; the player sends them again as MusicAudioC2S with the same sequence number and the server relays them to everyone.

#### HostRestarting (0x19)

Sent by a host that restarts to install an update and will host the same room again (see [10-updates.md](10-updates.md)). The server sends it three times to every connected client and then stops without a Bye. It is optional: older clients ignore it and use their normal reconnect.

| Field | Bytes | Value |
|-------|-------|-------|
| message type | 1 | `0x19` |
| seconds | 2 | big-endian: how long the host expects to need |

A client keeps reconnecting for `seconds` (clamped to 10 to 180) instead of giving up after 2 minutes. The value is cleared when the client is admitted again. Because the message arrives over the encrypted session, only the host can send it.

### 2.9.3 Relay rules

- Voice is forwarded to every admitted user except the sender and except deafened users.
- Voice from a server-muted sender is dropped.
- Per-user limit: **100 voice packets/s**, with bursts of up to **50 packets** allowed. Packets above the limit are dropped.
- Voice packets with Opus payload larger than **400 bytes** are dropped.
- The server drops a user after **10 s** without received packets.
- The client reconnects after **5 s** of silence. Backoff starts at 0.5 s, doubles on each attempt, and is capped at 5 s.

#### Video relay (screen sharing)

- Video is accepted only from an admitted user who is sharing now, and only with the stream epoch of the current share. Other video is dropped.
- Video goes only to users who are watching that share. It is never sent back to the sharer.
- At most **2** sharers at a time. Another user who tries gets Caps with reason `2`.
- Video from one sharer is limited to **1500 packets/s**, with bursts of up to 600. ViewerFeedback from one user has its own limit of **50/s**. ShareState and Watch use the control limit (10/s, burst 20).
- The server keeps the last **1024** VideoS2C packets of each stream. A viewer's NACK is answered from this cache, with the retransmit flag set, and only to that viewer. Retransmissions are limited to **300 packets/s per viewer**. A NACK for a packet that is not in the cache is ignored.
- The server NACKs the sharer for uplink gaps. Each sequence number is NACKed at most twice, and at most 64 are listed in one SharerFeedback.
- Keyframe requests reach the sharer at most once per second for each stream.
- Each viewer has its own queue per stream. The queue drains at `clamp(1.25 x the stream's peak input rate over the last second, 600 kbit/s, 7.5 Mbit/s)`. If the host sets an upload limit, all video together stays within it. A queue holds 300 ms of data (never less than 256 KiB, so one keyframe always fits) or 512 packets. On overflow the oldest packets are dropped and a keyframe is requested.
- Voice never waits behind video queues.
- Share sound (types `0x10` and `0x11`) is relayed like video, to the watchers of the sharer only and never back to the sharer, but through a priority lane of each viewer queue: it leaves before any queued video and is not held back by the video rate or the upload limit, so it never waits behind a keyframe. It is accepted only while the sharer shares, is not paused, announced sound in its ShareState, and uses the current stream epoch. The limit is **100 packets/s** per sharer with bursts of up to **50**. The lane holds 64 packets; when it is full the oldest go. The server counts sound with the video bytes (the screen share category) in its meter.
- The design and the reasons are in [08-screen-share.md](08-screen-share.md), sections 8.4 and 8.5.

#### Music relay

- Music audio is accepted only from the user who owns the stream now, with the current epoch, and is never sent back to the player. It goes to every admitted user who listens (PingMusic) and is not deafened. One stream per room: another user who tries gets Caps with reason `2`.
- It uses the priority lane of the pacer like share sound. The limit is **100 packets/s** per player with bursts of **50**. Track data has its own limits (2 text messages/s, 30 art chunks/s) and MusicNack from one listener **20/s**; repairs are limited to **150 frames/s** per listener.
- The server keeps the last **128** frames, the current track data and the stream state, and nothing after the music ends. The server counts music in its own meter category.
- The server NACKs the player for uplink gaps, at most twice per sequence number and 32 numbers per message.
- The design is in [09-music-player.md](09-music-player.md).

### 2.9.4 Waiting room and safety code

- A confirmed invite-mode session waits until the host allows or denies it. While waiting it receives only Pong, Status and Bye, and its voice is dropped.
- Safety code = Crockford base32 of the first 5 bytes of SHA-256(`"squadvoice sas"` || Noise handshake hash), shown as `XXXX-XXXX` on both sides.

### 2.9.5 Names

- Must be valid UTF-8.
- Control characters, bidi-override characters, and invisible characters are removed.
- Maximum 32 bytes.
- Duplicate names receive a ` (2)` suffix.

### 2.9.6 State synchronization

There is no reliable stream. State is resent periodically as full snapshots (Roster at once on a real change, otherwise every 3 s or 5 s; Ping every 1 s; LinkStats every 3 s; Status every 1 s while waiting). Packet loss self-heals, and there is no head-of-line blocking.

Screen sharing state is soft state too. A share (ShareState) is sent every **1 s**, and the server drops it **3 s** after its last refresh. A watch (Watch) is sent every **1 s** and expires **3 s** after its last refresh. Feedback (ViewerFeedback, SharerFeedback) is sent every **500 ms**, and each message replaces the one before. A lost message is repaired by the next one.

## 2.10 Invite code

### 2.10.1 Format

```
SQ1-<Crockford base32 of the raw bytes, no padding>
```

Raw bytes, in order:

| Field | Size | Notes |
|-------|------|-------|
| host static public key | 32 | X25519 |
| secret | 32 | random; used as the invite PSK |
| count | 1 (u8) | number of candidates, maximum 8 |
| candidates | variable | see below |
| checksum | 2 | first 2 bytes of SHA-256 over all preceding bytes |

Candidate:

| Field | Size | Notes |
|-------|------|-------|
| family | 1 (u8) | `4` = IPv4, `6` = IPv6 |
| IP address | 4 or 16 | |
| port | 2 (u16) | big endian |

Derived sizes: an IPv4 candidate is 7 bytes and an IPv6 candidate is 19 bytes. The raw length is 67 + the sum of candidate sizes. The base32 length is ceil(raw bytes x 8 / 5) characters.

### 2.10.2 Invite ID

- Invite ID = first 8 bytes of SHA-256(`"squadvoice invite id"` || secret).
- The ID travels inside the encrypted Init payload. The secret is never sent.

### 2.10.3 Invite options

| Option | Values |
|--------|--------|
| Expiry | 15 min, 1 h (default), 24 h |
| Uses | 1 (default) to 15 |

- Invites are single-use by default.
- Invites exist only in the host's memory. Restarting the host revokes all invites.
- The host can list and revoke invites.
- An invite with uses left is reserved to the client key waiting on it. A use is consumed when the host allows or denies that client.

### 2.10.4 Encoding and decoding

- Alphabet: Crockford base32, `0123456789ABCDEFGHJKMNPQRSTVWXYZ`, no padding.
- Output is uppercase.
- Parsing ignores letter case, spaces, and dashes after the `SQ1-` prefix.
- A code with a wrong checksum is rejected.

### 2.10.5 Candidate sources

Maximum 8 candidates, in this set:

1. STUN public address
2. UPnP external address
3. Manually configured public address
4. LAN IPv4 address
5. VPN adapter addresses (Radmin, Hamachi, Tailscale, ZeroTier)
6. Global IPv6 address

Loopback and link-local addresses are excluded.

The client sends its Init to all candidates at once. The first valid Response wins.
