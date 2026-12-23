# 2. Protocol v2 and Invite Code

This is protocol **version 2**: the transport of version 1 (Noise per hop) with a new layer on top, in which everything a member sends is **sealed end to end** and the forwarder (the host's server part) holds no content key. The design and its reasons are in [11-e2e-and-relay.md](11-e2e-and-relay.md); this chapter is the wire format as implemented in local mode (the host's own PC is the forwarder). Version 1 is **legacy**: a v2 host never talks to a v1 app, and a v2 app never talks to a v1 host (see 2.5.2). Where this chapter says "v1" it names what changed.

Layers:

1. **Transport** (this chapter, 2.2 to 2.9): one Noise session per member to the forwarder. It authenticates the member to the forwarder, hides everything from the network and lets the forwarder do admission, rate limits and routing.
2. **Content** (2.11 and 2.12): inside the transport payload, each message is a small **routing header** in the clear (to the forwarder only) plus a **sealed blob** with AES-256-GCM under a key only the members hold, and a 64-byte Ed25519 **signature** by the sender's device key. The routing header is the additional data of the seal.
3. **Pairwise channels** (2.12): Noise channels between two members' device keys, carried through the forwarder as opaque datagrams. They carry the join request, the signed member list and the keys.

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

Noise prologue: the ASCII string `squadvoice/2`. Pairwise channels use the prologue `squadvoice/2 pair` followed by the 8-byte room ID, so a channel of one room cannot complete in another.

"Sealed" below means AES-256-GCM encryption as performed inside Noise. Sealed fields carry ciphertext followed by the 16-byte tag.

## 2.3 Message types

| Type | Name | Direction | Notes |
|------|------|-----------|-------|
| `0x01` | Init | client to server | Noise message 1, plus mac1 |
| `0x02` | Response | server to client | Noise message 2 |
| `0x03` | Update required | server to client | the answer to an Init of another version (2.5.2) |
| `0x04` | Cookie reply | server to client | the answer to an Init with no valid mac2, when the host is busy with strangers (2.5.3) |
| `0x10` | Data | both | session-encrypted datagram |

Payload message types inside Data are listed in section 2.9.2.

## 2.4 Init (0x01)

Client is the Noise initiator. The client pins the host static public key from the invite (or from its saved room).

### 2.4.1 Wire layout (180 bytes)

| Offset | Size | Field | Notes |
|--------|------|-------|-------|
| 0 | 1 | type | `0x01` |
| 1 | 1 | version | `2` |
| 2 | 146 | Noise message 1 | see 2.4.2 |
| 148 | 16 | mac1 | see 2.4.4 |
| 164 | 16 | mac2 | see 2.4.5. Zeros when the sender holds no cookie |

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
| mode | 1 (u8) | `0` = member, `1` = invite, `2` = claim, `3` = manage (both to a private relay only, see 2.13) |
| invite ID | 8 | zeros if mode is member, claim or manage |
| reserved | 33 | must be zero. In claim mode bytes 17 to 48 are the claim proof and byte 49 is zero. In v1 these bytes were the user name; in v2 the forwarder never learns a name (it is in the signed member list, 2.12) |

### 2.4.4 mac1

- mac1 = first 16 bytes of HMAC-SHA256(key, data), where:
  - key = SHA-256(`"squadvoice mac1"` || host static public key)
  - data = all bytes of the datagram before mac1 (bytes 0 to 147)
- mac1 is checked **first**, in constant time, before any curve operation.
- A datagram with an invalid mac1 is dropped silently. Strangers without the host public key cannot make the host perform public-key work or receive a reply.

### 2.4.5 mac2 and the cookie

- mac2 = first 16 bytes of BLAKE2s-256 keyed with a cookie, over bytes 0 to 163 of the Init (everything before mac2).
- The cookie is the first 16 bytes of BLAKE2s-256 keyed with the host's secret, over the sender's address (an IPv4 address as 16 bytes) and port. It is made for one address and one port only.
- The host's secret changes every **2 minutes**. The previous secret stays valid, so a cookie lives at least 2 minutes.
- An Init with a valid mac2 has proved that its sender receives at the address it sends from. An Init with no valid mac2 has not. mac2 is checked after mac1 and costs only hashes: no curve work and no state per source address.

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

### 2.5.2 Update required (0x03)

A v2 host that receives an Init whose **mac1 is valid** but whose version byte is not `2` answers with one datagram and nothing else:

| Offset | Size | Field |
|--------|------|-------|
| 0 | 1 | type `0x03` |
| 1 | 1 | the host's protocol version |
| 2 | 8 | the first 8 bytes of the Init's ephemeral key (offset 2 of every version's Init), so that only the sender recognises it |

It is 10 bytes, much smaller than the Init, so it cannot amplify. The mac1 construction is the same in every version, so the host decides without any public-key work. A v2 client that receives it (or sees it for its own Init) ends with "update required" and shows that the room runs another version. A datagram without a valid mac1 gets no answer at all.

### 2.5.3 Cookie reply (0x04)

When the host is busy with strangers, it answers an Init whose **mac1 is valid but whose mac2 is not**, instead of doing public-key work for it. This happens when the shared bucket of such Inits (20 a second, burst 50, all sources together) is empty. All cookie replies and update-required answers together are capped at 1000 a second (burst 1000).

| Offset | Size | Field | Notes |
|--------|------|-------|-------|
| 0 | 1 | type | `0x04` |
| 1 | 1 | version | `2` |
| 2 | 16 | mac1 | the mac1 of the Init it answers, so only the sender of that Init recognises it |
| 18 | 16 | cookie | see 2.4.5 |

It is 34 bytes, smaller than an Init, so it cannot amplify traffic. It creates no session.

What the client does: it keeps the cookie for **2 minutes**, per host address and per local port. It accepts a reply only if it echoes the mac1 of its own current Init and comes from the address it sent to. It then repeats the Init at once, with mac2 made from the cookie. A reply that brings the cookie it already holds does nothing, so replies cannot make it loop.

## 2.6 PSK selection

The Noise `psk2` pattern uses a 32-byte PSK chosen by the server from the Init:

| Mode | PSK | Accepted when |
|------|-----|---------------|
| invite (1) | the invite's 32-byte secret, found by invite ID | the invite exists, is not expired, has uses left, and is not revoked |
| member (0) | 32 zero bytes | the client's static public key is a remembered member, is a person **allowed once who has not left** (see 2.9.4), or is the host's own member client. A person allowed once is forgotten when it leaves (Bye `leave`, or not back within the reconnect window); after an update restart of the host, the resume file keeps those who are still present |

Any other case is dropped silently.

Client-side result: if no Response arrives within **5 s**, the client reports that the host is unreachable or the invite is expired, used up, or revoked.

## 2.7 Timestamps and retransmits

- The server stores the greatest Init timestamp seen for each client static public key.
Checks, in order:

1. An exact repeat of an Init (byte-identical, mac2 aside) receives the cached Response, and only while its session is still unconfirmed. A repeat for a confirmed session gets nothing.
2. An Init whose timestamp is **lower than or equal to** the stored value is dropped.

- Timestamps are stored only for Inits that pass authorization (valid invite or approved member), so the table stays bounded.
- The client retransmits a byte-identical Init every **250 ms**. A client that gets a cookie reply (2.5.3) sends the Init again at once, with mac2.
- The client never sends an Init timestamp that is not greater than the last one it sent. It takes the timestamps from a stamper that keeps the greater of the clock and one more than the last value, and stores that value in `init-stamp` in its data folder. So a clock that goes back does not lock the device out.

## 2.8 Session rules and limits

- A session is **unconfirmed** until its first valid Data packet. An unconfirmed session has a **5 s** lifetime and is not visible in the roster or to other users.
- A confirmed session replaces an older session with the same client static public key.
- Banned keys (kicked clients) cannot establish a session until the server restarts.

| Limit | Value |
|-------|-------|
| Handshakes per source IP (Inits with a valid mac2) | 5/s, burst 10. A whole /64 counts as one source for IPv6 |
| Handshakes, global (Inits with a valid mac2) | 500/s, burst 500 |
| Inits with a valid mac1 but no valid mac2, all sources together | 20/s, burst 50. An Init beyond it gets a cookie reply (2.5.3) if the cap of cookie replies allows, and nothing otherwise |
| Cookie replies and update-required answers, all sources together | 1000/s, burst 1000 |
| Unconfirmed sessions of people who are not approved | 8 maximum. One unconfirmed session per key; a person who is approved has one of its own |
| Invite rejected while the room is full or locked | one unconfirmed rejected session per invite |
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
| `0x19` | HostRestarting | server to client |
| `0x1A` | PairC2S | client to server |
| `0x1B` | PairS2C | server to client |

Types `0x09` to `0x0F` are screen sharing. They were added after v1.1.0, and older peers ignore them. Types `0x10` and `0x11` carry the sound of a share and were added after v1.2.0; older peers ignore them too (the payload type is a different namespace from the datagram type `0x10` of section 2.3). The design is in [08-screen-share.md](08-screen-share.md).

Types `0x12` to `0x18` are the music player, added after share sound; older peers ignore them. The design is in [09-music-player.md](09-music-player.md).

Types `0x1A` and `0x1B` carry the pairwise channels (2.12). In v2 the types that carry content (Voice, VideoC2S/S2C, ShareAudioC2S/S2C, MusicState, MusicInfo, MusicMeta, MusicMetaS2C, MusicAudioC2S/S2C) have a **clear routing header and a sealed blob** (2.11); the layouts below are the v2 ones. The other types (Ping, Pong, Roster, Bye, Status, LinkStats, Caps, ShareState, Watch, ViewerFeedback, SharerFeedback, MusicNack, HostRestarting, PairC2S/S2C) are routing and control data for the forwarder and are not sealed; none of them carries a name or any text.

#### Voice c2s (0x01)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x01` |
| key epoch | 4 (u32) | the epoch of the key that sealed the blob: the roster epoch (2.12) |
| seq | 2 (u16) | frame sequence number |
| flags | 1 | bit 0 = last frame of talkspurt |
| sealed blob | 87 + N | the Opus bytes N (CBR; at the selected quality 50, 70 or 100 bytes per 20 ms frame, 60 to 100 with in-band FEC), sealed and signed (2.11.2) |

The clear header (type, key epoch, seq, flags) is the additional data of the seal. Datagram size: 33 + 87 + N bytes (220 bytes for a 100-byte Opus packet; v1 was 129). The 33 is the data header (9), the data tag (16) and the voice header (8). The 87 is the seal (key ID 1, counter 6, tag 16) and the signature (64). Against v1 a packet carries 91 more bytes (23 seal, 4 key epoch, 64 signature). At 50 packets a second the seal and the signature add about 35 kbit/s per speaking sender, 25.6 kbit/s of it for the signature.

#### Voice s2c (0x02)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x02` |
| user ID | 1 (u8) | set by the server from the sender's session; not taken from the client |
| key epoch, seq, flags | 4 + 2 + 1 | as c2s |
| sealed blob | 87 + N | unchanged by the server |

The receiver selects the key by (user ID, key epoch, key ID) and opens the blob with the c2s header (without the user ID) as additional data. A forwarder that changes the user ID selects another member's key, one that changes any other header field breaks the tag; both only make the packet fail to open.

#### Ping c2s (0x03)

Sent every **1 s**, and immediately when state changes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x03` |
| client timestamp | 8 (u64) | milliseconds |
| state flags | 1 | bit 0 = muted, bit 1 = deafened, bit 2 = the received-loss byte is downlink loss measured from the packet counters, bit 3 = this client listens to the music player (it understands the music messages and has not muted the Music player) |
| last RTT | 2 (u16) | milliseconds |
| received loss | 1 (u8) | percent. Downlink loss when state flags bit 2 is set |
| echo token | 8 | the roaming token of the newest Pong this client received, zero before the first. It proves that the client receives at the address it sends from (2.9.7) |

Payload size: 21 bytes.

Loss measurement: each receiver measures loss from the AEAD packet counter over a 15 s window and reports it only after at least 10 expected packets. Late or reordered packets are not loss.

#### Pong s2c (0x04)

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x04` |
| echoed timestamp | 8 (u64) | copy of the Ping timestamp. Zero in the notice Pong sent to a new address (2.9.7) |
| roaming token | 8 | the session's token for the address the Pong goes to (2.9.7) |

Payload size: 17 bytes.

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


In v2 an entry holds **no name**: the forwarder does not know names. Entry size 5 bytes. The names, the keys and the flags of the member list come from the host-signed member list (2.12); the forwarder's entry only routes (who is in the room) and carries the flags the forwarder itself owns.

#### Status s2c (0x07)

Sent every **1 s** while the client is waiting, and immediately on change.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x07` |
| status | 1 (u8) | `0` waiting, `1` admitted, `2` denied, `3` full, `4` locked |
| host | 1 (u8) | the user ID of the host's own member client (`0` if unknown). Clients open the pairwise channel to it |

Payload size: 3 bytes.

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
| reason | 1 (u8) | `0` leave, `1` kicked, `2` host closed, `3` denied, `4` restart, `5` relay stopped |

Payload size: 2 bytes. Denied and kicked clients do not reconnect automatically. Reason `4` is a leave for an update restart of the app: the person comes back, so a person allowed once keeps the admission for the reconnect window (a plain leave `0` ends it, 2.9.4). Reason `5` is what a private relay says to everyone when its program stops (an upgrade or a restart of the service): the members of a relay room treat it as a lost connection and reconnect by themselves, while `2` (the owner reset the relay, or a member is not allowed here while the owner is away) ends their session.

#### Caps s2c (0x09)

Sent after every roster send to that user, and at once when that user's permission to share changes.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x09` |
| caps | 4 (u32) | Bit 0: the server supports screen sharing. Bit 1: this user may start a share now |
| reason | 1 (u8) | Why bit 1 is clear: `0` ok, `1` not allowed by host policy, `2` room busy (two sharers already), `3` stopped by host (until the user sends an inactive ShareState), `4` server-muted |

Payload size: 6 bytes. A client that never receives Caps treats screen sharing as unsupported.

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

Payload size: 3 bytes. A watch expires **3 s** after its last refresh. Watching yourself, or a user who is not sharing, is ignored. This message is for the forwarder's **routing** only. The key of the share is handed out over the pairwise channel (WatchRequest and ShareKey, 2.12.3); a forwarder that routes video to someone who did not get the key only wastes bandwidth.

#### VideoC2S (0x0C)

Sent by the sharer. One fragment of one encoded H.264 access unit (Annex B), sealed with the **share key** (2.11.3).

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0C` |
| key epoch | 4 (u32) | the share epoch of the key that sealed the blob |
| stream | 1 (u8) | Stream epoch |
| seq | 2 (u16) | Per-stream packet sequence number. Wraps |
| flags | 1 | Bit 1 only: retransmit (a repair copy). It is set by whoever repairs (the forwarder's cache, a sharer's resend) and is **not** part of the additional data of the seal. Other bits are malformed |
| sealed blob | 87 + 11 + N | see below |

Sealed plaintext (11 + N bytes): frame (u16), frag (u16), frags (u16, 1 to 1024, `frag < frags`), flags (bit 0 keyframe), ts (u32, sharer capture time in ms), then N bytes of Annex-B data, N from 1 to 1064. The forwarder sees only stream, seq and the retransmit flag, which is all its NACK cache, pacer and keyframe-request throttling use; it cannot tell a keyframe from a delta frame. The additional data of the seal is: type, key epoch, stream, seq (8 bytes).

Payload size: 9 + 87 + 11 + N bytes, at most 1171, inside the 1175-byte limit of 2.9.1 and the 1200-byte datagram. The video packetizer's fragment size is 1064 bytes of data, the largest that still fits with the seal and the signature.

#### VideoS2C (0x0D)

Sent by the server to each watcher of the share: the same, with the sharer's user ID after the message type (set by the server from the session, never taken from the client).

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x0D` |
| sharer | 1 (u8) | set by the server |
| key epoch, stream, seq, flags | 4 + 1 + 2 + 1 | as c2s; the forwarder sets the retransmit flag on repair copies |
| sealed blob | as c2s | unchanged by the server |

Payload size: at most 1172 bytes (10 + 87 + 11 + 1064).

#### ShareAudioC2S (0x10)

One 20 ms frame of the sound of a share, from the sharer to the server. Stereo Opus, 48 kHz, application AUDIO, constrained VBR at about 96 kbit/s (64 kbit/s while the video rate control is low), in-band FEC on. Sealed with the **share key**.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x10` |
| key epoch | 4 (u32) | the share epoch of the key |
| stream | 1 (u8) | The stream epoch of the share, the same as in its ShareState and video. Sound of any other epoch is dropped |
| sealed blob | 87 + 7 + N | |

Sealed plaintext (7 + N bytes): seq (u16, counts the frames actually sent; it does not advance while the sender is in DTX, so a pause is not a loss), ts (u32, capture time in ms on the clock of the video `ts`), flags (bit 0: DTX, the last frame before a pause), then N bytes of Opus, N from 1 to 400. The additional data is type, key epoch, stream. There is no retransmission: a viewer conceals loss with Opus FEC and PLC.

#### ShareAudioS2C (0x11)

The same, with the sharer after the message type (set by the server). Payload size: 7 + 87 + 7 + N bytes, at most 501.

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

Sent by the player every second while music plays, and three times when it stops. The application name is user-visible text, so it is sealed (with the **room key**, stream type 4).

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x12` |
| flags | 1 | bit 0 = active (a stop is a state without it) |
| epoch | 1 (u8) | stream epoch of this run; audio and track data of any other epoch are dropped |
| quality | 1 (u8) | `0` low (96 kbit/s), `1` normal (128), `2` high (320). Informative |
| key epoch | 4 (u32) | the roster epoch of the room key |
| sealed blob | 87 + N | the app name, N at most 32 bytes |

The additional data is type, `MusicActive`, epoch, quality, key epoch: the same bytes whether the player sent them or the forwarder repeats them in a MusicInfo. The server creates the stream from an accepted active state and ends it when no state arrives for 3 s. A refused state (policy, busy, muted, stopped by host) is answered with Caps.

#### MusicInfo s2c (0x13)

Sent to every admitted user when something changes, every 2 s while music plays, and three times when it ends. A client treats 6 s without one as the end.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x13` |
| flags | 1 | bit 0 = music plays; otherwise nothing more follows |
| player | 1 (u8) | user ID, set by the server |
| epoch | 1 | |
| quality | 1 | as MusicState |
| key epoch | 4 (u32) | of the sealed name below |
| sealed blob | 87 + N | the player's last sealed app name, repeated unchanged by the forwarder |

The forwarder repeats the **last sealed name** it holds, which the player refreshes every second under its newest key. A repeated copy is a replay for a receiver that already opened it, so a receiver keeps the name it opened last for that player and epoch (the "MusicInfo name fallback").

#### MusicMeta c2s (0x14) and MusicMetaS2C (0x15)

The track text and the album art, sealed with the room key (stream type 3, "track data"). The S2C form has the player's user ID after the type; the server relays it to everyone but the player after checking the epoch.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x14` or `0x15` |
| key epoch | 4 (u32) | |
| epoch | 1 | |
| version | 1 (u8) | counts the tracks of a run; art chunks belong to the text of the same version |
| kind | 1 | `0` text, `1` art chunk |
| art chunks | 1 | for text: the number of chunks announced; for a chunk: the count |
| art index | 1 | for a chunk: its index; for text `0` |
| sealed blob | 87 + N | |

Sealed plaintext, kind `0`: title length (1) and title (at most 96 bytes), artist length (1) and artist (at most 64), art length (u16, at most 12288). Kind `1`: the chunk data (1 to 1000 bytes). The art is a JPEG of at most 12 KB, 96 x 96; the receiver checks its length and header before showing it. Texts are sanitized on parse. The additional data is the clear header.

Limits: 2 text messages per second (burst 4) and 30 art chunks per second per player.

The forwarder caches the newest copy of each piece for late joiners. A player seals its repeats with its newest key, so after every new room key (somebody joined or left) it sends all track data again on the next three polls, and the forwarder passes on the first three copies of a new key epoch of each piece at once (not only after the 5 s rate limit). A member who joins during music reads the track within a few seconds.

#### MusicAudioC2S (0x16)

Sealed with the room key (stream type 2). The stream epoch and the sequence number are clear, because the forwarder keeps the repair ring by them.

| Field | Size | Notes |
|-------|------|-------|
| message type | 1 | `0x16` |
| key epoch | 4 (u32) | |
| epoch | 1 (u8) | stream epoch |
| seq | 2 (u16) | frames actually sent; does not advance during DTX |
| sealed blob | 87 + 5 + N | |

Sealed plaintext (5 + N bytes): timestamp (u32, ms since the player started the stream), flags (bit 0 = DTX: the last frame before a pause of the sound), then N bytes of Opus, N from 1 to 1000, stereo, 20 ms.

Payload size: 8 + 87 + 5 + N bytes, at most 1100. The music limit is larger than the 400 bytes of voice and share sound because a frame at 320 kbit/s is about 800 bytes. The largest S2C datagram is 1101 + 9 + 16 = 1126 bytes, inside the 1200-byte limit. A repair copy has the same sealed blob; the receiver accepts it once (the replay window).

#### MusicAudioS2C (0x17)

As MusicAudioC2S with the player's user ID after the message type (set by the server). Payload size: 9 + 87 + 5 + N bytes, at most 1101.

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
- Voice packets whose sealed blob is larger than **487 bytes** (400 bytes of Opus plus the 87 bytes of seal and signature) or has no content are dropped. The forwarder cannot look inside the blob.
- The server drops a user after **10 s** without received packets.
- The client reconnects after **5 s** of silence. Backoff starts at 0.5 s, doubles on each attempt, and is capped at 5 s.

#### Video relay (screen sharing)

- Video is accepted only from an admitted user who is sharing now, and only with the stream epoch of the current share. Other video is dropped.
- Video goes only to users who are watching that share. It is never sent back to the sharer.
- At most **2** sharers at a time. Another user who tries gets Caps with reason `2`.
- Video from one sharer is limited to **1500 packets/s**, with bursts of up to 600. ViewerFeedback from one user has its own limit of **50/s**. ShareState and Watch use the control limit (10/s, burst 20).
- The server keeps the last **1024** VideoS2C packets of each stream. A viewer's NACK is answered from this cache, with the retransmit flag set, and only to that viewer. Retransmissions are limited to **300 packets/s per viewer**. A NACK for a packet that is not in the cache is ignored.
- The server NACKs the sharer for uplink gaps. Each sequence number is NACKed at most twice, and at most 64 are listed in one SharerFeedback.
- Keyframe requests reach the sharer at most once per second for each stream. The forwarder cannot see which fragments are keyframes (the flag is sealed), so it sizes its queues by bytes and by the sequence numbers.
- Each viewer has its own queue per stream. The queue drains at `clamp(1.25 x the stream's peak input rate over the last second, 600 kbit/s, 7.5 Mbit/s)`. If the host sets an upload limit, all video together stays within it. A queue holds 300 ms of data (never less than 256 KiB, so one keyframe always fits) or 512 packets. On overflow the oldest packets are dropped and a keyframe is requested.
- Voice never waits behind video queues.
- Share sound (types `0x10` and `0x11`) is relayed like video, to the watchers of the sharer only and never back to the sharer, but through a priority lane of each viewer queue: it leaves before any queued video and is not held back by the video rate or the upload limit, so it never waits behind a keyframe. It is accepted only while the sharer shares, is not paused, announced sound in its ShareState, and uses the current stream epoch. The limit is **100 packets/s** per sharer with bursts of up to **50**. The lane holds 64 packets; when it is full the oldest go. The server counts sound with the video bytes (the screen share category) in its meter.
- The design and the reasons are in [08-screen-share.md](08-screen-share.md), sections 8.4 and 8.5.

#### Music relay

- Music audio is accepted only from the user who owns the stream now, with the current epoch, and is never sent back to the player. It goes to every admitted user who listens (PingMusic) and is not deafened. One stream per room: another user who tries gets Caps with reason `2`.
- It uses the priority lane of the pacer like share sound. The limit is **100 packets/s** per player with bursts of **50**. Track data has its own limits (2 text messages/s, 30 art chunks/s) and MusicNack from one listener **20/s**; repairs are limited to **150 frames/s** per listener.
- The server keeps the last **128** frames, the newest sealed copy of the current track data and the stream state, and nothing after the music ends. It holds no key for any of it. The server counts music in its own meter category.
- The server NACKs the player for uplink gaps, at most twice per sequence number and 32 numbers per message.
- The design is in [09-music-player.md](09-music-player.md).

### 2.9.4 Waiting room, safety code and allow once

- A confirmed invite-mode session waits until the host allows or denies it. While waiting it receives only Pong, Status and Bye, may send pairwise messages **to the host only** (this is how it asks to join), and its voice is dropped.
- **Safety code** = Crockford base32 of the first 5 bytes of SHA-256(`"squadvoice sas2"` || host Ed25519 key || member Ed25519 key || member X25519 key), shown as `XXXX-XXXX` on both sides. It depends on the device keys only, so neither the forwarder nor a network observer can influence it (in v1 it came from the Noise handshake hash).
- **Allow once** lasts until the person **leaves**: a Bye `leave`, closing the app, or not being back within the reconnect window of 2 minutes after a crash or a lost network. A Bye `restart` (an update restart of the app, or of the host: the resume file keeps those still present) counts as a lost network. After a leave the person needs a new invite and a new approval; in v1 a person could come back until the host restarted.
- **Allow** (and remember) stores the device in the host's `members.json` with its X25519 key, Ed25519 key and name.

### 2.9.5 Names

- Names live only in the host-signed member list (2.12.3); the forwarder never sees one. (A v1 Init carried the name; in v2 those bytes are reserved and zero.)
- Must be valid UTF-8.
- Cleaning (`SanitizeName`): control, bidi-override and invisible characters are removed, including the default-ignorable ones (for example U+034F, U+2065, the variation selectors and the tag characters). Runs of whitespace become one space, and leading and trailing whitespace is removed. A run of more than 3 combining marks is cut down to 3.
- Maximum 32 bytes, cut on a character boundary. An empty result becomes `Player`.
- Comparison (`NameKey`) is only for telling names apart, never for display or for the wire. It folds compatibility forms (NFKC), case, Arabic yeh, alef maksura and kaf to their Persian forms, tatweel and harakat, Arabic-Indic and Persian digits to ASCII, and a small set of Cyrillic and Greek letters that look like Latin ones. Two names with the same key are shown as one, so they must be told apart.
- Names signed by an older version stay readable: a name that only the earlier, laxer cleaning left alone is still accepted and is cleaned before it is shown or compared.
- The host gives duplicate names a ` (2)` suffix when it signs the list (the first free number, compared by the comparison key), so the rule is the same for everybody.

### 2.9.6 State synchronization

There is no reliable stream. This holds for the pairwise channels too (2.12): every item sent over them (a handshake, the member list, a key, a watch request) is repeated on a decaying schedule (0.3, 0.7, 1.5, 3, 5 s, then every 10 s) and handled idempotently.

In particular: State is resent periodically as full snapshots (Roster at once on a real change, otherwise every 3 s or 5 s; Ping every 1 s; LinkStats every 3 s; Status every 1 s while waiting). Packet loss self-heals, and there is no head-of-line blocking.

Screen sharing state is soft state too. A share (ShareState) is sent every **1 s**, and the server drops it **3 s** after its last refresh. A watch (Watch) is sent every **1 s** and expires **3 s** after its last refresh. Feedback (ViewerFeedback, SharerFeedback) is sent every **500 ms**, and each message replaces the one before. A lost message is repaired by the next one.

### 2.9.7 Roaming

A session moves to the address of its newest authenticated packet (2.9.1). Whoever holds a session's keys could otherwise send a valid packet with a false source address and make the forwarder send bulk data to a stranger. So a session has a **roaming token**, which is 8 bytes and new for every address:

- Every Pong carries the session's token for the address it goes to. A Ping echoes the newest token it received (the echo token of 2.9.2).
- A new address (a packet that moves the session) gets a new token, and the forwarder at once sends that address a **notice Pong** with the token and timestamp zero. The notice is limited to 5 a second per session. The client answers a new token with a Ping, so a real change of address is proven after about one round trip.
- Until a Ping from the current address echoes the current token, the forwarder sends the session **no bulk data**: video (VideoS2C, repairs included), share sound (ShareAudioS2C), and music audio and track data (MusicAudioS2C, MusicMetaS2C). Voice and control traffic still go.
- The address a session was confirmed on counts as proven from the start.

## 2.10 Invite code

### 2.10.1 Format

```
SQ2-<Crockford base32 of the raw bytes, no padding>
```

Raw bytes, in order:

| Field | Size | Notes |
|-------|------|-------|
| mode | 1 (u8) | `0` = local (the forwarder is the host's own app), `1` = relay (the forwarder is a private relay, 2.13) |
| forwarder static public key | 32 | X25519; the key the Init is made to and mac1 is made with. In local mode it is the host device key |
| host Ed25519 public key | 32 | the room authority; the member pins it and accepts member lists signed by it only |
| host device X25519 public key | 32 | the responder of the member's pairwise channel to the host |
| room ID | 8 | chosen once by the host, kept across restarts (`room.json`) |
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

Derived sizes: an IPv4 candidate is 7 bytes and an IPv6 candidate is 19 bytes. The raw length is 140 + the sum of candidate sizes (the 138 fixed bytes, then a 2-byte checksum; v1: 67). The base32 length is ceil(raw bytes x 8 / 5) characters.

**Old codes.** A code that starts with `SQ1-` is recognised and refused with a clear message ("That invite is from an older version of SquadVoice. Ask the host to update the app and send you a new invite."); it is not treated as garbage. A v1 app reading an `SQ2-` code says it is invalid.

**Saved rooms** pin the same values (forwarder key, host Ed25519 key, host device key, room ID). A room saved by v1 pins only the forwarder key, which in local mode is the host's device key. The v2 app connects with it and **learns the other two** from the host (2.12.5): no new invite is needed.

### 2.10.2 Invite ID

- Invite ID = first 8 bytes of SHA-256(`"squadvoice invite id"` || secret).
- The ID travels inside the encrypted Init payload. The secret is never sent.

### 2.10.3 Invite options

| Option | Values |
|--------|--------|
| Expiry | 15 min, 1 h (default), 24 h |
| Uses | 1 (default) to 15 |

- Invites are single-use by default.
- Invites exist only in the host's memory (and, encrypted, in the update resume file). Restarting the host without an update revokes all invites.
- The host can list and revoke invites.
- An invite with uses left is reserved to the client key waiting on it. A use is consumed when the host allows or denies that client.

### 2.10.4 Encoding and decoding

- Alphabet: Crockford base32, `0123456789ABCDEFGHJKMNPQRSTVWXYZ`, no padding.
- Output is uppercase.
- Parsing ignores letter case, spaces, and dashes after the `SQ2-` prefix.
- A code with a wrong checksum is rejected.

### 2.10.5 Candidate sources

Maximum 8 candidates, in this set:

1. STUN public address
2. Port mapping external address (PCP, NAT-PMP or UPnP)
3. Manually configured public address
4. LAN IPv4 address
5. VPN adapter addresses (Radmin, Hamachi, Tailscale, ZeroTier)
6. Global IPv6 address

Loopback and link-local addresses are excluded.

The client sends its Init to all candidates at once. The first valid Response wins.

## 2.11 Content sealing

Every message that carries content has a **clear routing header** and a **sealed blob** (layouts in 2.9.2). The forwarder routes, caches and rate-limits by the header, forwards the blob unchanged and adds only the sender's user ID outside it.

### 2.11.1 Keys

| Key | Owner | Seals | Lifetime |
|-----|-------|-------|----------|
| **room sender key** | each member | voice, music audio, track data, music app name | one roster epoch |
| **share key** | each sharer | share video, share sound | until a watcher leaves (2.12.3) |

Both are 32 random bytes (`SenderKey`: class, epoch u32, key ID u8, secret). A key is named by (sender user ID, class, epoch, key ID). **Keys are never stored on disk and never reused:** every process start, every roster epoch and every share rotation makes a new random key, and the new Sealer starts its packet counter again, so a (key, nonce) pair never repeats. The room key of epoch E has key ID 0; share keys of one share count the key ID up, with the epoch of the roster at that moment.

### 2.11.2 Seal and open

```
subkey = HKDF-SHA256(secret = key, salt = none,
                     info = "squadvoice e2e v2 content" || stream(1) || epoch(4 BE) || keyID(1))
nonce  = stream(1) || 0x00 0x00 0x00 || counter(u64 BE)          (12 bytes)
sealed = keyID(1) || counter(6 BE) || AES-256-GCM(subkey, nonce, plaintext, AAD = clear header)   (counter starts at 1)
```

Stream types: `1` voice, `2` music audio, `3` track data, `4` member state (the music app name), `0x11` share video, `0x12` share sound. The sealed blob adds **23 bytes** (key ID, counter, tag), and the packet ends with the **64-byte signature**, so a content packet adds 87 bytes in all (`proto.SealedOverhead`). Each stream type has its own subkey and counter, so two kinds of content never share a nonce. A receiver accepts a counter once (a 1024-wide replay window per key and stream, so reordering is fine and a replay is not) and refuses counters above 2^48-1.

The additional data is the routing header exactly as the sender sent it (its client-to-server form, without the sender's user ID and without the forwarder's retransmit flag). A forwarder that changes any header field, or that swaps the sender's user ID (which selects another member's key), makes the packet fail to open; it never produces other content.

**Signature.** Every content packet is `sealed || sig`, where `sig` is an Ed25519 signature (64 bytes) by the sender's device key over:

```
"squadvoice e2e v2 sig" || stream(1) || len(header)(2, big-endian) || header || key ID(1) || counter(6, BE) || ciphertext || tag
```

`header` is the same routing header as the additional data of the seal, so the signed bytes bind the routing fields (epoch, sequence number) to the sender as well as the key.

The verification key is never taken from the packet. It is the Ed25519 key of the sender's entry in the signed member list (hosted mode), or the key of the owner-signed registry entry or guest pass (away mode), in each case the entry whose X25519 key the pairwise channel proved (2.12). A key holder who is not the sender cannot make a packet that verifies as the sender's.

Receiver order, per packet:

1. key lookup by (sender, class, epoch, key ID); unknown key: drop;
2. replay window, read only: a counter already seen or too old: drop;
3. AES-GCM open (an outsider or the forwarder fails here, cheaply);
4. Ed25519 signature check over the signed bytes above: fail, drop, and the plaintext is discarded unread;
5. only now the replay window records the counter.

So a forged packet never uses up a counter of the real sender. Costs measured on the development machine: sealing with the signature about 15 µs per packet, verifying and opening about 35 µs.

### 2.11.3 Who has which key

- A member holds the room key of every other member in the current member list, delivered over the pairwise channel (2.12.3). A new key replaces the old one; the old one stays usable for **5 s** (the keyring grace) so packets in flight still open, then it is wiped.
- A member is removed from the list: everybody wipes its keys at once, and nobody sends it a new key. Whatever it received before stays readable to it; nothing after.
- A member who joins gets only the keys made after it joined: every roster epoch makes new keys, so packets captured earlier cannot be opened.
- The **share key** goes only to the members who are watching (2.12.3). The host, as a member, gets it only when it watches.

### 2.11.4 Not sealed

Ping, Pong, Roster (forwarder), Bye, Status, LinkStats, Caps, ShareState, Watch, the feedback messages, MusicNack, HostRestarting and the pairwise datagrams stay in the transport layer only. They hold no name and no text; they show who is in the room, when somebody speaks, shares or plays music, and sizes and timing.

## 2.12 Pairwise channels, member list and keys

### 2.12.1 Transport of a pairwise message

PairC2S (`0x1A`): type, destination user ID, opaque bytes (1 to 1173). PairS2C (`0x1B`): type, **sender** user ID (set by the forwarder from the session), opaque bytes. The forwarder checks only who may talk to whom: an admitted user to any other admitted user; the host's own member client also to a waiting user (to answer its handshake); a waiting user **to the host only** (on a relay, the manage session of the room stands in for an absent owner, 2.13.5). It limits each session to 100 pairwise datagrams a second (burst 100) and never parses the opaque part. Everything else is dropped silently.

The opaque part, in the client:

| First byte | Content |
|------------|---------|
| `1` | Noise handshake message 1 |
| `2` | Noise handshake message 2 |
| `3` | one fragment of a sealed message: msgNo (u16), index (u8), count (u8), up to 1000 bytes; a message is at most 8192 bytes before sealing |
| `4` | "hello": the sender lost its channel state, please start a new handshake |
| `5` | "intro" (relay rooms, 2.15.3): the sender's own 32 byte transport key, a hint for the handshake |

### 2.12.2 Channels

- A joining member opens a Noise **IK** channel to the host's device key (known from the invite or saved room). The host learns the member's X25519 key from the handshake and checks it against the one in the join request.
- Between two members a Noise **KK** channel; the member with the lower X25519 key initiates. Both keys come from the signed list.
- Suite `Noise_{IK,KK}_25519_AESGCM_SHA256`, prologue `squadvoice/2 pair` + room ID, empty handshake payloads. After the handshake the two transport keys seal each message with AES-256-GCM and an explicit 64-bit counter (replay window), so lost, duplicated and reordered datagrams are fine. Handshake message 1 is 96 bytes (IK) or 48 bytes (KK), message 2 is 48 bytes. The host answers at most 5 handshake starts per second (burst 8) from one peer, because each costs a public-key operation.
- A restarted peer sends "hello" or a new handshake; the old channel is replaced once a message opens on the new one.
- A host that gets a message over a channel it does not have answers with "hello" (rate limited), so that the member opens a new channel. This is how members open a new channel after the owner returned at once with the same user ID (see 14.13).

### 2.12.3 Pairwise messages

Each sealed plaintext is one type byte and a fixed layout; every decoder demands the exact length.

| Type | Name | Direction | Layout |
|------|------|-----------|--------|
| `1` | JoinRequest | member to host | X25519(32) Ed25519(32) binding(64) nameLen(1) name. The binding is Ed25519 over `"squadvoice e2e v2 id"` + X25519 key |
| `2` | RosterUpdate | host to member | the signed member list |
| `3` | SenderKey | member to member | sender user ID(1) class(1)=1 epoch(4) keyID(1) key(32) |
| `4` | ShareKey | sharer to watcher | sharer user ID(1) epoch(4) keyID(1) key(32) |
| `5` | WatchRequest | watcher to sharer | sharer user ID(1) |
| `6` | WatchStop | watcher to sharer | sharer user ID(1) |
| `7` | RelayMove | owner to member | `type(1)=7 \| room(8) \| version(4) \| addrLen(1) \| SQR1 bytes \| signature(64)` (2.15.8) |
| `8` | HostHello | host to member | Ed25519(32) binding(64) room ID(8) |
| `9` | HelloRequest | member to host | nothing |
| `10` | DocHave | member to member | registry version(4) rules version(4) (2.15.4) |
| `11` | DocRegistry | member to member | the signed registry |
| `12` | DocRules | member to member | the signed rules |
| `13` | GuestPass | owner to guest, guest to member | the signed guest pass (2.15.6) |
| `14` | PassEnd | guest to member | pass ID(8): the guest is leaving |
| `15` | DocName | admitted to admitted | the signed room name (2.14) |
| `16` | NameHave | the answer to a DocName | name version(4) |

A client ignores a message of a type it does not know: the channel stays as it was. Clients up to 2.1.3 do so with 15 and 16.

The sender user ID inside a key message must be the user ID whose channel it arrived on, so a forwarder that swaps IDs only causes failures. A key is accepted only from a member of the current list, on the channel of the device the list holds under that ID.

**Member list (RosterUpdate).** Signed by the host with its Ed25519 key:

```
format(1)=1 | room ID(8) | epoch(4 BE) | host X25519(32) | host Ed25519(32) | count(1)
per member: user ID(1) | X25519(32) | Ed25519(32) | flags(2 BE) | nameLen(1) | name
signature(64) = Ed25519("squadvoice e2e v2 roster" || everything above)
```

At most 32 members, strictly ascending user IDs, canonical names. A member accepts a list only if it is signed by the pinned host key, is for this room and has a higher epoch than the last accepted. The host makes a list when a person is admitted, leaves, is removed or renamed, when the forwarder's admitted users and the join requests agree (the user ID of the forwarder must carry the device key of the join request), and when a listed member opens a new channel to the host (it may have restarted). The epoch counter is persisted and only goes up, across restarts and updates.

**What a member accepts.** A member list counts only when it arrives on a channel that proved the **pinned** host device key. The user ID the forwarder calls the host is only a routing hint, which a forwarder can lie about; a validly signed list stays valid for ever, so a list on any other channel is not accepted. The host lists a person only under the user ID whose forwarder key equals the key in that person's join request. A user ID that a device gets after another member had it is therefore not that member's place, and the device is listed only if its own join request checks out.

**New channels of a listed member.** When a listed member opens a new channel to the host (it may have restarted, so its keys are gone), the host holds the old list back from that member until a new list is signed. The first such channel makes a new list at once; after that the host makes at most one list per **2 s** for these channels (`bumpGap`). Members that wait together share one list.

**No key twice.** A member never gives a device a key it made before that device lost its state. A device that lost its state is a device whose channel was replaced by a new one, or that comes back under another user ID while the old one still listed, so its keyring is empty. The sender's record of which keys went to a device, and over which channel, is kept per device key (`mayGiveLocked`). Keys made after that moment are given as usual.

**Keys on every epoch.** Whenever a list is accepted, every member in it makes a **fresh** room key for that epoch and sends it as SenderKey to every other member (repeated on the decaying schedule until the next change). A member who is not in the new list gets no key. Receivers keep the previous epoch's key for 5 s.

**Watching (share keys).** A member who presses Watch sends the forwarder the routing Watch (above) and sends the sharer a **WatchRequest** over their channel, again every 0.5 s until the key arrived and then every 2 s. The sharer, on a request from a member of the list, records it as a watcher and sends it the current **ShareKey**; it forces a keyframe. The key goes to nobody else, the host included. When a watcher stops (WatchStop, sent three times), is not heard from for 6 s (a lost stop), or leaves the list, the sharer makes a **new** share key (key ID + 1 at the current roster epoch, a new counter), sends it to the remaining watchers and forces a keyframe, so a former watcher cannot open the frames sent after. Replacements are spaced 400 ms apart. A watcher takes a share key only from a sharer it asked, and wipes the key when it stops.

### 2.12.4 Join sequence

1. Noise handshake with the forwarder (Init/Response), the forwarder admits or holds the user (waiting room, invite or remembered).
2. The member opens the IK channel to the host and sends the **JoinRequest** (repeated until it gets a list that names it: a list made from the request of an earlier session under the same user ID is not an answer). The host drops a request when its sender leaves. The host shows the person's name and the safety code.
3. After Allow, the host signs a list with the person in it and sends it to every member; everyone makes a new key for the epoch and sends it to everyone.
4. The member is *connected* once the forwarder admitted it and its list holds it under its user ID.

### 2.12.5 Saved rooms of v1 (HostHello)

A v1 saved room pins only the host's device key; the member does not know the host's Ed25519 key or the room ID, and the room ID is part of the pairwise prologue. The member therefore opens a **bootstrap channel**: an IK channel with the empty room ID. The host accepts a handshake that fails with its room ID once more with the empty ID, and keeps such a channel apart. On it the host answers **only** a HelloRequest, with a **HostHello**: its Ed25519 key, the binding of that key to its device key, and the room ID. The member checks the binding (`VerifyBinding`) against the pinned device key, and that the channel's peer key is that device key, then pins both, drops the bootstrap channel, opens the real one and saves the room with the new pins. The binding alone proves nothing (anyone can sign one over a public key); it is the Noise channel to the pinned device key that makes it trustworthy, which is the same trust the v1 room had.

## 2.12.6 Update restart and resume

Keys are **never persisted**. When the app restarts for an update (docs/10-updates.md) every member makes new sender and share keys and opens its channels again. A host's resume file (encrypted, short-lived) carries, besides the forwarder state of v1 (lock, admitted keys, bans, mutes, policies, invites): the **room ID**, the last roster epoch (so the room continues with a higher one), the signed member **registry** and **rules**, and the signing keys of the people allowed once who are still present (they must show the same key when they come back). The member list itself is made again from the people who return. A guest's restart reports a Bye `restart`.

## 2.14 Signed registry and rules (host documents)

The host signs them; in local mode it keeps them, and in relay mode the owner pushes them to the relay (2.13.3) and members exchange them (2.15.4). Both are signed with the host's Ed25519 key under their own label and carry the room ID and a **version** that only goes up (the counters are persisted in `room.json`, ahead of use, so a crash cannot repeat a version; the signed documents are stored in `registry.sig` and `rules.sig`).

- **Registry** (`"squadvoice e2e v2 registry"`): the remembered members that have a known signing key (at most 64, the newest): X25519, Ed25519, name, and the flag "can join without the owner" (bit 0, on by default; `members.json` stores it inverted as `needsOwner`). A v1 member without a signing key joins the registry the first time it joins with v2.
- **Rules** (`"squadvoice e2e v2 rules"`): who may share (everyone, only the owner, nobody), who may play music, the video upload limit and the lock.

- **Layout** of the body (then the signature, 64 bytes): `format(1)=1 | room(8) | version(4 BE) | owner X25519(32) | owner Ed25519(32) | count(1)`, then per entry `X25519(32) | Ed25519(32) | flags(2 BE) | nameLen(1) | name`, then **`minPass(4 BE)`**, then **`endedCount(1)`** and that many 8 byte pass IDs.
- **Minimum** (`minPass`): the lowest issue number (2.15.6) of a guest pass that still lives. Every pass with a lower number is dead for good, whatever the list says. The owner sets it to the lowest issue number of a live pass (the next number to be issued if there is none), and it never goes back. So the owner only has to remember the ended passes at or above it.
- **Ended guest passes** (part of the registry): the guest passes the owner ended, **oldest first, no duplicates, at most 64**. The owner ends a pass when it kicks the guest (the registry is signed and pushed **before** the Kick), when it removes the person from the remembered members, when the guest says PassEnd on its own channel, when a person allowed once is remembered or allowed again with a new pass (the older pass ends), and when it gave up on a guest that has been away from the relay for **3 minutes**. A pass whose "allow once" never reached the relay is ended as well.
- **Overflow**: when more ended passes lie at or above the minimum than the registry can list, the oldest live pass ends too, which raises the minimum, until the rest fits. So no pass is left alive by forgetting an ended one. Passes known only by ID are cut oldest first as a last resort.
- The largest signed registry is **6995 bytes** (64 entries with 32 byte names, 64 ended IDs, the minimum), which fits seven chunks of 1000 bytes and the pairwise limit. Every holder of a newer registry puts the listed IDs into its set of ended passes (`e2e.PassSet`), raises its minimum, and verifies its peers again; the relay ends any listed pass it still holds and disconnects that guest; a guest that finds its own pass listed drops it. The list survives a restart of the owner's app (it is read back from `registry.sig`, and travels in the update resume).
- **Owner's passes file**: the passes the owner issued and that have not ended are kept in `guestpasses.json` (signed, in hex, at most 256). A missing or damaged file counts as no passes, and then every pass ever issued is dead: the minimum goes to the next number to be issued. The owner's counter for passes (`room.json`) is stored ahead of use, like the registry and rules versions.

A new version is signed only when the content or the list of ended passes changes.

**Room name** (relay rooms only, docs/14 14.14). A third document of the same kind, with the label `"squadvoice e2e v2 room name"`:

```
format(1)=1 | room(8) | version(4 BE) | owner X25519(32) | owner Ed25519(32) | nameLen(1) | name
signature(64) = Ed25519("squadvoice e2e v2 room name" || everything above)
```

143 to 174 bytes. The name is 1 to 32 bytes of valid UTF-8 that the text cleaning of names leaves unchanged (2.9.5): no control or hidden characters. Decoders demand the exact length. A member takes a name only if the pinned owner signed it, it is for this room and its version is higher than the one held (version 0 never); it saves the signed document with the room. The owner signs a new version only when the name changes; the counter is `nameReserved` in `room.json` and the document is `roomname.sig`.

**The relay is never given it.** It goes only as a pairwise message (2.12.3, type 15), from the owner's session and from every member that holds it, and only to a person who is admitted: one in the owner's member list, or verified while the owner is away (2.15.2), on the channel of that device. It is repeated on the schedule of 2.12.3 until the peer sends NameHave (16) with that version or a higher one, or sends a name of that version or higher itself. A receiver answers a DocName at most once per 200 ms on a channel. A peer that never answers (up to 2.1.3) is sent the name every 10 s.

## 2.13 Private relay additions

The private relay `squadvoice-relay` is the same forwarder as the host's own (2.9.3 relay rules, 2.8 limits), with these additions. The design is in [11-e2e-and-relay.md](11-e2e-and-relay.md), the operation in [12-relay.md](12-relay.md).

### 2.13.1 Who may connect

All Inits are Noise IKpsk2 v2 with mac1 made with the relay's public key. Everything not listed is dropped without any reply; the one exception is the update-required answer (2.5.2) to a mac1-valid Init of another version.

| Init mode | PSK | The relay answers when |
|---|---|---|
| claim (2) | `HKDF-SHA256(claim code bytes, info "squadvoice relay claim psk")` | the relay has no owner, a claim code that is not expired (10 minutes) and unused, and the Init's claim proof matches |
| member (0), owner | zero | the static key is the owner's X25519 key |
| member (0), remembered | zero | the key is in the newest owner-signed registry and either the owner is connected or the entry has "can join without the owner" |
| member (0), guest | zero | the key holds an active guest pass: allowed once and not left (Bye) or gone for more than the 2 minute reconnect window; ended pass IDs are kept for ever (the newest 1024), and the passes a registry lists as ended end at once. A pass whose issue number is below the registry's minimum (2.14) is refused |
| invite (1) | the invite secret | the owner registered the invite, it is not expired, used up or revoked, **and the owner can answer**: connected, or holding a manage session of the room (2.13.5) |
| manage (3) | zero | the Init is made to the key of any room and the static key is the owner's. Rooms are managed only with the first room's key (the key of the `SQR1` address). Its timestamp is compared only with those of earlier manage Inits (2.13.5) |

Claim proof (Init payload bytes 17 to 48): `HKDF-SHA256(claim code bytes, info "squadvoice relay claim proof")`. The relay stores the PSK and `SHA-256("squadvoice relay claim proof hash" || proof)`, never the code. The proof is what makes a wrong code fail silently: Noise IKpsk2 mixes the PSK in only after the first message, so the PSK alone would not stop the relay from answering.

A claim code is 16 Crockford base32 characters (80 bits, `XXXX-XXXX-XXXX-XXXX`), single use, valid 10 minutes.

### 2.13.2 Status and the owner

The Status message (2.9.2) carries the user ID of the owner while the owner is connected and admitted, and **0 ("no host")** otherwise. In a relay the owner's session is the host's. One exception: while the owner is not connected and a manage session of the room is (2.13.5), a Status that says **waiting** names that session's user ID, so that the waiting person opens its pairwise channel to it. Members are never told of that ID.

### 2.13.3 Owner control messages (Data payload types 0x20 to 0x2E)

Only the owner's own admitted session may send 0x21 to 0x29 (a manage session may send 0x21 to 0x24, 2.13.5); from any other session they are dropped without an answer. 0x20 is accepted only on a claim session; once that session has won the claim, a repeated 0x20 with the same keys and room is answered with Ack OK again and changes nothing (the first Ack may have been lost). Parsers demand the exact length; all integers are big endian. Messages 0x21 to 0x29 start with `type | seq(2)`; the relay answers each with an Ack and answers a retransmission (same seq, remembered for the last 128) with the first result without doing the work again. The sender retransmits until it is answered. The relay does the work of 0x20 to 0x29 one message at a time, in the order of arrival, on a goroutine of its own, so that a slow disk delays an Ack but never voice or pings; a message whose session is gone or is no longer the owner's when its turn comes, or that finds 64 messages already waiting, is dropped without an answer. A message that names a user ID means the person who had it when the message arrived; if that person has left by its turn, the answer is "not found", also when somebody else has the ID by then.

| Type | Message | Layout after the type byte |
|---|---|---|
| 0x20 | Claim | seq(2) room(8) ed25519(32) binding(64): the owner's room ID, signing key and `Sign(ed25519, "squadvoice e2e v2 id" \|\| session X25519)` |
| 0x21 | RegisterInvite | seq(2) id(8) secret(32) ttl seconds(4, 1 to 86400) uses(1, 1 to 15); `id` must be the invite ID of `secret`. Registering again changes nothing |
| 0x22 | RevokeInvite | seq(2) id(8) |
| 0x23 | Decide | seq(2) waiting id(4) decision(1): 0 deny, 1 allow once (followed by the signed guest pass, 151 to 182 bytes: it carries the issue number and the name the owner approved, 2.15.6), 2 allow and remember (the owner then pushes a registry that holds the member) |
| 0x24 | PushDoc | seq(2) kind(1: 1 registry, 2 rules) xfer(1) index(1) count(1, 1 to 7) chunk(1 to 1000): a signed document in chunks; the ack of the chunk that completes it carries the result. The relay keeps at most 2 unfinished transfers. A new transfer of the same kind replaces an unfinished one of that kind (a crash or a lost chunk must not keep a slot); a chunk that makes the document too large cancels the transfer |
| 0x25 | Kick | seq(2) uid(1) |
| 0x26 | ServerMute | seq(2) uid(1) on(1: 0 or 1) |
| 0x27 | StopShare | seq(2) uid(1) |
| 0x28 | StopMusic | seq(2) uid(1) |
| 0x29 | Sync | seq(2): send the state now |
| 0x2A | Ack | seq(2) code(1): 0 ok, 1 not found, 2 rejected, 3 full, 4 more chunks needed, 5 could not save |
| 0x2B | RelayStatus | proto(1) flags(1) registry version(4) rules version(4) members(1) max members(1) waiting(1) invites(1) egress kbit/s(4) ingress kbit/s(4) uptime s(4) version length(1) version(0 to 24, printable ASCII) |
| 0x2C | Waiting | count(1, at most 16) then per person: id(4) uid(1) transport key(32) age s(2). Names are not known to the relay: they come from the person's pairwise join request |
| 0x2D | Invites | count(1, at most 32) then per invite: id(8) uses left(1) seconds left(4) reserved(1). Never the secret |
| 0x2E | Members | count(1, at most 32) then per user: uid(1) transport key(32) flags(1: 1 owner, 2 guest, 4 server muted, 8 sharing, 16 music, 32 remembered) |

The relay sends 0x2B to 0x2E to the owner on every change and at least every 2 seconds.

The relay verifies every signed document with the owner's Ed25519 key stored at claim time, for the room ID stored at claim time, and accepts a registry or rules version only if it is strictly newer than the newest it holds (resending the held one is acknowledged). Guest passes are checked the same way and must be for the key of the waiting person. A removed registry member is disconnected at once, and so is a guest whose pass the registry lists as ended (2.14): the relay ends that pass and refuses it from then on. Rules (share and music policy, video upload limit, lock) are applied by the relay itself, also while the owner is away.

### 2.13.4 Relay address `SQR1`

`SQR1-` followed by Crockford base32 (case, spaces and dashes ignored) of:

| Field | Size | Notes |
|-------|------|-------|
| format | 1 | `1` |
| relay X25519 public key | 32 | the Noise static key and the key mac1 is made with |
| candidate count | 1 | 1 to 8 |
| candidates | per candidate: kind(1) = 4 or 6, address(4 or 16), port(2) | public addresses |
| checksum | 2 | first 2 bytes of `SHA-256("squadvoice sqr1 checksum" \|\| everything before)` |

The bytes without the checksum (at most 186) are what a signed relay move (2.12) carries. Relay invites (2.10) use mode `1` and put the relay key, the relay's candidates, and the owner's signing and device keys and room ID.

### 2.13.5 Manage session (Data payload types 0x30 to 0x38)

The relay's owner uses a session of its own, opened with Init mode 3, for two things (14.5): on the **first room**, to create, delete and list rooms; on **any room**, to approve the people who wait there while the owner is not in it. Nobody else learns that a relay has this: a manage Init from any other key, to a relay without an owner or to a forwarder that is not a relay gets exactly what an invalid Init gets, no reply, and nothing is kept for it. A relay of version 2.1.3 or older does not know mode 3 and is silent too. The app cannot reach this yet: the client side is the Go package `internal/relayctl` only.

**The session.** It is no member of any room. The Response gives it user ID 0; it is in no roster, takes no place, does not count as the owner being connected, and leaves the owner's other sessions alone, as they leave it. The relay reserves a user ID of the room for it (the highest free one), which only waiting people are told; a session that replaces it takes the same ID, and the ID is free again when the session ends. There is one per room at a time: a confirmed one replaces the older one, without a message to it. It is confirmed by its first Data packet, and ends after the silence timeout, on reset-owner, when the relay fails closed and when the relay stops (the last three with a Bye). The client sends an **empty payload** about once a second to confirm and keep it. The relay sends it no Ping answer, Status or roster.

The session carries only the messages below. Everything else on it is dropped without a reply, Ping and Bye included, and messages 0x30 to 0x38 on any other session are dropped the same way. Messages 0x30 to 0x32 are served on the first room only and dropped on any other; there the relay takes at most 20 requests a second (burst 20) and lets at most 16 wait for the one in work, which can be writing to disk; what is over that is dropped.

All integers are big endian and parsers demand the exact length. `request` is a number the client chooses, not 0, which the answer repeats. The client sends a request until it is answered (every 300 ms, for 6 s). The relay remembers no requests, because each may be done again.

| Type | Message | Layout after the type byte |
|---|---|---|
| 0x30 | CreateRoom | request(4) room(8) capacity(1: 0 for the largest, or 2 to 16). A room with this ID that exists is answered with its key and not changed |
| 0x31 | DeleteRoom | request(4) room(8). A room that was deleted before is answered OK; an ID the relay never held is "not found" |
| 0x32 | ListRooms | request(4) offset(1: 0 or 22) |
| 0x33 | RoomCreated | request(4) key(32): the room's public key, the answer to a CreateRoom that succeeded |
| 0x34 | RoomAck | request(4) code(1): 0 OK (a delete), 1 not found, 2 ID not usable (zero, the first room's, or a deleted room's), 3 too many rooms, 4 capacity not 2 to 16, 5 the first room cannot be deleted, 6 could not save |
| 0x35 | RoomList | request(4) generation(4) total(1: 1 to 32) offset(1: 0 or 22) count(1), then per room: id(8) key(32) flags(1: 1 first room) members(1) waiting(1) registry version(4) rules version(4) |

**Pages.** A datagram holds 22 rooms, so a list of more takes two. `count` is exactly `min(total - offset, 22)`, or 0 when offset is not below total; the first room, and only it, is the first entry of the page at offset 0. `generation` changes whenever a room is created or deleted. The client takes two pages as one list only if both have the same generation and total, and starts again otherwise (three times, then it gives up). A lost, repeated or late page cannot be mistaken for another, since each page is asked for with its own request number.

**Approving people.** On the manage session of a room these are carried too:

| Type | Message | Layout after the type byte |
|---|---|---|
| 0x36 | ListWaiting | request(4, not 0) |
| 0x37 | WaitingList | request(4: of the ListWaiting it answers, 0 for a notice) revision(4) flags(1: 1 the owner is in the room) count(1, at most 16), then per person: id(4) uid(1) transport key(32) age s(2) |
| 0x38 | ManageClose | nothing: the session ends now |
| 0x21 to 0x24, 0x2A | RegisterInvite, RevokeInvite, Decide, PushDoc, Ack | as in 2.13.3. The relay checks them exactly as from the owner's session |
| 0x1A, 0x1B | PairC2S, PairS2C | 2.12.1, to and from **waiting** people only |

- The relay sends a WaitingList notice once when the list or its flag changes. It is not repeated: the client asks with ListWaiting (once a second), which also keeps the session. A list with a lower revision than one already seen is late; the revision starts again when the relay restarts.
- While the owner is connected to the room with an ordinary session, that session is the owner: waiting people and the manage session cannot reach each other (flag 1). Decide and PushDoc still work.
- A member can never send to the manage session or get anything from it, whatever user ID it uses.
- Invites are accepted while a confirmed manage session exists. Waiting people stay when the owner leaves such a room. When the manage session ends and the owner is not connected, they get Bye "host closed"; ManageClose makes that happen at once, otherwise it takes the silence timeout.
- The limits of waiting people are unchanged (4 at once, 2 minutes, 256 pairwise messages and 128 KiB each). From a manage session the relay takes at most 100 approval messages a second (burst 100), and its pairwise messages are limited like anyone's. The client answers at most 2 first handshake messages a second per user ID (burst 5) and 8 in all (burst 16).

**The order of an approval.** A guest takes part only if it holds the document that admits it, so the owner's side does: (1) for "allow and remember", PushDoc the new registry and wait for its Ack; (2) send the person the registry or the signed guest pass over the pairwise channel (and the rules); (3) wait until the person shows it holds it (DocHave with that registry version or higher, or the pass sent back), repeating the same datagrams; (4) only then Decide. Without a receipt the person is not admitted, and the owner's side takes back what it issued (a registry without the entry, or the pass listed as ended).

**What a client can tell from silence.** Init mode 3 has no refusal. When it is not answered, the client sends the same Init with the version byte set to 0 and a new mac1. A host that holds the key answers that with "update required" (2.5.2) without reading who sent it. An answer means the relay is there and did not take the manage session: it is older than room management (or, for the key of a further room, older than approving from outside), or this device is not its owner, or it has none, and these cannot be told apart. No answer means the relay cannot be reached (or the address is of another relay, or it has sent as many such answers as its limits allow).

## 2.15 The room without its owner

A relay room goes on while the owner is away (docs/11 11.7.1). Then nobody signs a member list, so who is in the room and which keys exist have to be decided by the members themselves, from the documents only the owner can sign. This section is the whole rule set. It applies only to a session of a room that lives on a relay; in local mode the host is always the authority and nothing here is used.

### 2.15.1 Two modes, decided by the member

A member of a relay room is in one of two modes at any moment.

- **Hosted**: it holds a member list (2.12) of the pinned owner that names this device under its user ID on the current link, and the forwarder's Status names an owner (host user ID not 0). Everything in 2.12 applies unchanged.
- **Away**: every other time: the Status says "no owner", or a link just came up and no list has arrived yet. The rules below apply.

The switch is made locally and from verified data only. Hosted to away: the Status host becomes 0 (a forwarder that lies about it only makes the members talk to each other directly). Away to hosted: a member list signed by the pinned owner, naming this device, arrives on the channel to the user ID the Status calls the owner (a list with the epoch already held counts: the owner repeats it). A forwarder that claims "the owner is back" without the owner's list changes nothing.

**Entering away mode.** The member takes its keys and watchers only from verified data. When it goes away, every peer that is not verified after the documents were checked loses its keys and its place as a watcher at once. A peer whose channel is still being set up, and whom the registry will verify, keeps what it has, so that it costs no gap.

**A withheld list.** A hosted member that accepts a newer owner's registry, which drops a person of its current list (or ends a guest pass that a listed person holds), expects the owner to sign a new list without that person. If the list does not come within **2 s**, the forwarder is taken to withhold it, and the member works as if the owner were away: it seals a new key at once without that person. A newer list of the owner takes over again through the usual offer. The only evidence is the owner's own signed registry. Another member's newer key epoch is deliberately not evidence, since any member could send one.

### 2.15.2 Who is a verified peer (away mode)

The forwarder tells a member which user IDs are in the room; it does not tell it who they are. A user ID is only a routing handle. A member opens a pairwise channel to each of them (2.15.3) and decides by the **static key the Noise handshake proved**:

1. The key is in the newest owner-signed registry (2.14) with the flag "can join without the owner": the peer is that entry, with the name and signing key of the entry.
2. Otherwise the peer sent a **guest pass** (2.12.3, type 13) that the owner signed for this room, whose guest is this key, and which this member has not seen end: the peer is that guest, with the name of the pass.
3. Otherwise the peer is **not verified**: it is sent no key and nothing it sends is played.

Nothing about a person comes from the forwarder: not a key, not a name, not a membership. Names shown while the owner is away are the names in the registry entry or the pass, which the owner signed.

### 2.15.3 Finding the peers: Intro

The pairwise channel between two members is Noise KK, which needs the peer's key beforehand. In hosted mode it comes from the member list. In away mode a member announces itself: it sends every other user ID in the forwarder's roster an **Intro** (opaque kind `5`, then its own 32 byte X25519 key; repeated on the decaying schedule of 2.12.3 until a channel exists). The key in an Intro is public and is only a hint: the member with the lower key starts the KK handshake to the hinted key, and a handshake can only complete with the holder of that key, so a forged hint (or a forwarder that swaps user IDs) makes the handshake fail and nothing else. An Intro that names another key than the one already known for that user ID means the user ID changed hands: its channel, keys and verification are dropped. A new handshake from a peer whose channel already exists means the peer lost its state (it restarted): its keys are dropped too, it sends new ones.

Sending the key hint costs nothing in secrecy (the forwarder sees every member's transport key anyway).

### 2.15.4 Documents and their gossip

The registry, the rules and a guest pass are **self-verifying**: a member takes one only when the owner's signature, the room and a newer version check out (versions never go back, 2.14), whoever sent it. They need no trusted channel, so any peer, verified or not, may hand them over, and a member that meets a peer with a newer one catches up without the owner.

Pairwise types (2.12.3): `10` DocHave (registry version u32, rules version u32), `11` DocRegistry, `12` DocRules, `13` GuestPass, `14` PassEnd (pass ID). On every channel a member sends DocHave (repeated on the decaying schedule, and again after it accepted a newer document); a peer that holds a newer version answers with the document, repeated on the same schedule until a DocHave shows the peer caught up. The owner's own session sends the same messages, so members get the documents while the owner is present; a member keeps the newest of each (and writes them to the saved room, so it can verify people the next time without having met the owner). Sizes: a registry is at most 6.5 KB, so the pairwise plaintext limit is 8192 bytes (7 datagrams). A member verifies a signature only for a version newer than the one it holds.

The owner also sends each person it allowed once their own pass (type 13, on the channel to that person); the guest keeps it, presents it on every channel, and says PassEnd on all of them when it leaves.

### 2.15.5 Epochs and keys (the epoch rule)

A key is named `(epoch u32, key ID u8)` and a receiver orders the keys of one sender by it (2.11.3).

- **Hosted epochs** (top bit 0) are the epochs of the owner's lists: a counter the owner stores, never reaching 2^31. The key of a member for list epoch E is `(E, 0)`. A member never accepts a list whose epoch has the top bit set.
- **Away epochs** (top bit 1) are made by each member for its own keys: `0x80000000 | n`, where `n` is a counter that starts at 1 when the program starts, goes up by one for **every key the member makes while it can be in away mode** (room keys, and the share keys of a relay room) and is never persisted or reused. The key ID is always 0. So a name never repeats for a sender in one run; a new run starts at 1 again, which is safe because a receiver drops every key of a sender whose channel was replaced (2.15.3) or who left the roster, and a key is random, never derived from its name.
- **The send set** of a member is the set of pairs (user ID, X25519 key) of verified peers that have an open channel and are in the forwarder's roster. **The room key is replaced whenever the send set changes** (somebody added, somebody gone, somebody no longer verified), with a fresh random key and a new counter value, sent at once to every peer in the new send set and to nobody else. Changes within 100 ms make one new key.
- **When the new key starts to seal.** A key that only **adds** peers, or one made because peers left the forwarder's roster, starts to seal after a hold of 250 ms (all current peers already hold the old key and get the new one first; the newcomer hears the member after the hold). The hold is **bounded**: a key that replaces a waiting one does not restart it, and the old key stops sealing one second after the first waiting key was announced, however often the room changes. A key made because a peer is **no longer verified** (the registry dropped it, its flag was switched off, its pass ended) seals at once, so that peer reads nothing sent from then on. A key is also made, sealing at once, when the send set becomes **empty** (nobody is left to announce it to, and the key that seals now may be one that a person who is gone holds), and when the owner leaves while somebody the owner's last list held is not verified now (its switch is off, no pass of it is here): that person may read only until the transition. A person whose channel is still being set up and whom the registry will verify, or a guest whose pass is here, costs no gap; a guest whose pass has not arrived yet counts as not verified (the pass is sent over every channel from the moment the guest is in the room, so in practice it is here).
- **Receiving.** In away mode a key is taken only from a verified peer, on that peer's own channel, with an away epoch, key ID 0, newer than the sender's current away key. In hosted mode only list epoch keys equal to the list's epoch are taken (as before), plus share keys of any epoch space from a sharer that was asked. Across the two spaces the numbers do not compare, so the first key of the other space replaces the current key of that sender (`Keyring.AddSwitch`); the replaced key stays usable for 5 s (2.11.3). A key whose epoch is of the wrong space for the member's mode is dropped.
- **Hosted to away** (the owner leaves): every member makes its away key, sends it to its verified peers, keeps sealing with its list-epoch key for the 250 ms hold, then switches. Receivers switch to the new key on arrival and keep the old for 5 s: voice never stops. **Away to hosted** (the owner returns): the owner signs a list as the join requests reach it, so its first list can lack people who are here; a member that has been running the room therefore keeps it until the list names every person it verified and sees (two seconds at most) and then the owner's list is accepted, every member makes its list-epoch key as in 2.12.3, announces it, and keeps sealing with the away key for 250 ms before it switches; receivers keep the away key for 5 s. In both directions no key is used twice: every key is a fresh random 32 byte secret with a fresh sealer and a fresh counter, and the names never repeat.
- **Share keys** of a relay room are always named with an away epoch `(0x80000000 | n, 0)`, a new `n` for every replacement, so one rule orders them in both modes.
- **Forced keys.** When a device of the send set may not be given the current key (2.12.3, "no key twice"), the member makes a new room key, with the normal hold, for that device. One device causes it **at most once a second** (`renewGap`). Changes of the send set itself are not limited by this rule. Until the new key is there, the device simply gets no key.

### 2.15.6 Guest passes in away mode

A guest pass is `format(1)=1 | room(8) | pass ID(8) | issue(4 BE) | guest X25519(32) | guest Ed25519(32) | nameLen(1) | name | signature(64)`, the signature `Ed25519(owner, "squadvoice e2e v2 guest pass" || everything before it)`, 151 to 182 bytes. The issue number is the owner's counter for passes (from 1, stored ahead of use in `room.json`): a registry with a minimum (2.14) kills every pass with a lower number for good. The name is the one the owner approved for the person (made unique among the people in the room and in the registry); it is what members show for the guest while the owner is away.

A guest's pass ends for a member in four ways: the **owner's registry lists it** (the owner kicked the guest, or the guest sent the owner PassEnd, or the owner gave up on it: 2.14), the guest sends the member PassEnd (a leave), the guest has not been in the forwarder's roster for the reconnect window (2 minutes), or a newer registry reaches the member. Only the first does not depend on who saw the guest leave: a member that joins later, restarts, or was offline gets the registry from the owner or from any member, and the owner's own app refuses the pass after a restart. A member never takes an ended pass again (a set of the newest 1024 ended IDs, `e2e.PassSet`). A guest that only lost its connection and is back inside the window is verified again with the same pass.

### 2.15.7 What a forwarder can and cannot do to an away room

It can drop, delay and reorder packets, and withhold documents. It cannot make a member send a key to a key that is not in an owner-signed document, make a member play a packet that the real sender did not seal, change a name, add a member, or bring back a registry or rules of an older version. It can show a member an older (validly signed) registry until someone with a newer one meets that member; it can keep an allowed-once guest **that left on its own** (and did not send PassEnd, for example a crash) connected to members that were offline when it left, until the owner signs a registry that lists the pass (the owner's app does when it learns the guest is gone from the relay for 3 minutes) and the member receives it (docs/11 11.11). A guest the owner **kicked** is refused by everybody that has the next registry.

**Known limit.** A forwarder that cuts a member off from the owner and from every other honest member can keep that member on an old list: no newer registry or list reaches it, so nothing tells it that the list is old. The member still never gives a key to a device the documents do not name, and it never plays a packet that the real sender did not seal.

### 2.15.8 Moving a room to a relay (RelayMove)

While members are connected to the owner's room on its own PC, the owner's session sends each of them the signed RelayMove (type 7, 2.12.3) over its channel, repeated on the decaying schedule, and again in every later local session for members that were absent. A member verifies it against the pinned owner key and room, accepts only a version above the one it saved, and replaces the saved room's address with the relay's (the room ID, owner keys, registry and rules stay). The owner's copy of the version counter is stored ahead of use like the other counters.
