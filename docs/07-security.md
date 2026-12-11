# 7. Security

This document describes the security design of SquadVoice: threat model, join flow, cryptography, hardening checklist, and known limits. Wire formats are in [02-protocol.md](02-protocol.md).

## 7.1 Threat model

| Party | Trust |
|-------|-------|
| Host | Trusted to relay. The host can technically access all audio (see 7.6). |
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

- **The host can access all audio.** The host relays audio, so the host sees decrypted content. Encryption is hop-by-hop, like DTLS-SRTP SFUs. Participants do not get end-to-end encryption from each other.
- **Participants see the host's IP address.** The invite contains the host's candidate addresses.
- **Metadata is visible.** Encryption hides content, not who talks when. Packet timing and sizes are observable.
- **Malware on a participant's PC is not protected against.**
- **No mid-session rekey.** Keys last one session.
- **Unsigned executable.** Windows SmartScreen warns on first run.
