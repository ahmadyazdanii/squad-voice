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
| state flags | 1 | bit 0 = muted, bit 1 = deafened, bit 2 = the received-loss byte is downlink loss measured from the packet counters |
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
| flags | 1 | bit 0 = muted, bit 1 = deafened, bit 2 = server-muted, bit 3 = host |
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

### 2.9.3 Relay rules

- Voice is forwarded to every admitted user except the sender and except deafened users.
- Voice from a server-muted sender is dropped.
- Per-user limit: **100 voice packets/s**, with bursts of up to **50 packets** allowed. Packets above the limit are dropped.
- Voice packets with Opus payload larger than **400 bytes** are dropped.
- The server drops a user after **10 s** without received packets.
- The client reconnects after **5 s** of silence. Backoff starts at 0.5 s, doubles on each attempt, and is capped at 5 s.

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
