# 11. End-to-end encryption and the private relay (design)

Status: phases 1 to 6 are implemented (11.13 to 11.17); phase 7 is the release of v2.0.0. This document is the phase 0 deliverable of the roadmap in section 11.12. The wire layouts of what is implemented are in [02-protocol.md](02-protocol.md) (protocol v2); where this design and that chapter differ, the chapter is right and the difference is listed in the note below.

## 11.1 Goals

1. **End-to-end encryption for everything a member sends**: voice, share video, share sound, music audio, track data, names and room state. Whoever forwards packets (the host's own forwarder or a relay server) cannot read any of it.
2. **Each member can read only what they are entitled to.** A screen share can be read only by the members watching it. A removed member cannot read anything sent after removal. A new member cannot read anything sent before joining.
3. **A private relay server** that a host runs on a Linux VPS, so nobody has to open a port at home, CGNAT and VPNs stop mattering, and the host's home upload is no longer multiplied by the number of members.
4. **The relay is private to its owner.** Only the owner's device can create a room on it. Everyone else gets in only with an invite from the owner, and still needs the owner's approval. A leaked IP address or relay address gives a stranger nothing.
5. One protocol and one code path for both ways of hosting (on the host's PC, or on a relay).

6. **A relay room lives without its owner.** In relay mode the room is permanent: remembered members can join it and talk under the room's rules while the owner is away. The owner stays owner and takes over again whenever they connect. In local mode the host must be present, as today.

Non-goals: co-hosts (moderators other than the owner; not planned); more than one room per relay (added in 2.2, see [14-rooms.md](14-rooms.md)); several owners per relay; mixing old (v1) and new clients in one room; hiding who talks when from the forwarder.

## 11.2 Roles and words

| Word | Meaning |
|---|---|
| **Member** | A person in the room, including the host. Runs the SquadVoice app. |
| **Host** | The member who owns the room. The **room authority**: admits, removes, mutes, sets rules, signs the member list. |
| **Forwarder** | The component that receives packets and forwards them to other members (the SFU). Either inside the host's app (**local mode**) or a relay server (**relay mode**). It never holds content keys. |
| **Relay** | `squadvoice-relay`, a Linux program that is a forwarder plus admission control, owned by one host. |
| **Owner** | The device that claimed a relay (section 11.7). Only the owner can host on that relay. |

## 11.3 Threat model

| Party | Can | Cannot |
|---|---|---|
| **Relay operator / compromised relay** | See members' IP addresses, connection times, member count, pseudonymous member keys, the member names the owner signed into the registry or a guest pass, packet sizes and timing (so who is talking when, and when a share or music runs). Drop, delay or reorder packets (availability). | Read or alter any content, any other name, track data or room state. Add a member, swap a member's key, or impersonate the host. Read anything without being a member. |
| **Host (room authority)** | Everything a member can, plus admit and remove members. In local mode also what a relay sees. | Read a share it is not watching. Read anything after leaving. Forge a member's media: every packet is signed by its sender's device key (11.9). |
| **Member** | Read what is sent to the whole room, and shares it watches. | Read a share it does not watch. Read anything before joining or after removal. Make packets that verify as another member's (11.9). |
| **Removed (kicked) member** | Keep what it already received. | Read anything sent after removal, even with the relay's help. |
| **Stranger with the relay's IP address** | Send packets to it. | Get any reply, any session or any CPU-heavy work. |
| **Remembered member while the owner is away** | Join the relay room, talk, share and play music as the room rules allow. | Admit anyone, use invites, kick, mute others for everyone, change rules or the registry. |
| **Stranger with a leaked relay address (`SQR1`)** | Make the relay check a MAC. | Claim the relay (claim code expired) or join a room (no invite secret). |
| **Holder of a leaked invite** | Knock until the invite is used up, expires or is revoked. | Get in without the host's approval (unchanged from v1). |
| **Network observer** | Same as today: sizes, timing, addresses. | Read headers or content (the transport layer stays encrypted). |

Out of scope, as today: malware on a member's PC, denial of service by flooding a link.

## 11.4 Architecture: two layers

```
 member A                      forwarder (host app or relay)                member B
 ┌──────────┐   transport (Noise, per hop)   ┌───────────┐   transport   ┌──────────┐
 │ content  │ ─────────────────────────────▶ │ sees only │ ────────────▶ │ content  │
 │ sealed   │   [hdr][E2E sealed content]    │ the hdr   │               │ opened   │
 └──────────┘                                └───────────┘               └──────────┘
        └──────────────── E2E content key (sender key) ───────────────────────┘
```

1. **Transport layer (per hop, kept from v1):** each member has a Noise session with the forwarder. It authenticates the member to the forwarder, hides everything from network observers, and lets the forwarder do admission, rate limits and routing. In relay mode the host also has a transport session with the relay, like any member.
2. **Content layer (end to end, new):** inside the transport payload, everything except a small routing header is sealed with keys that only the intended members have. The forwarder routes on the header and never sees the content.

The forwarder code is shared: the host app's server and the relay use the same blind forwarding core. In local mode the host's app runs the forwarder and, separately, a normal member client, so even the host app's forwarder holds no content keys.

## 11.5 Keys

Labels and sizes in this chapter are design values; chapter 2 (2.9.2, 2.11) has the exact wire formats.

All primitives are already in use or in the Go standard library: X25519 and Noise (`flynn/noise`), Ed25519 (`crypto/ed25519`), AES-256-GCM, SHA-256, HKDF-SHA256 (`crypto/hkdf`). No key agreement is hand-written: pairwise channels use Noise too.

| Key | Owner | Lifetime | Purpose |
|---|---|---|---|
| **Device X25519 key** (exists) | each device | long-term, DPAPI | Noise static key for transport and pairwise channels |
| **Device Ed25519 key** (new) | each device | long-term, DPAPI, same file | Signs the device's own announcements and every content packet it sends (11.9); the host's one signs the member list. The host key is pinned by invites and saved rooms |
| **Relay X25519 key** | relay | long-term, file mode 0600 | Noise static key of the relay; in the relay address |
| **Pairwise channel** | each pair of members | per room session | Noise between device X25519 keys: `IK` from a joining member to the host (the member knows the host key from the invite; the host learns the member's), `KK` between other members (both keys known from the signed member list). Carries the join request, the member list, sender keys and other private control messages. Forward secret. Relayed by the forwarder as opaque messages |
| **Room sender key** | each member | one epoch | Seals what this member sends to the whole room: voice, music, track data, its own state. The packets are signed with the device Ed25519 key |
| **Share key** | each sharer | one share epoch | Seals one screen share (video and share sound). Given only to its current watchers |

The host's member client now uses the **device** keys (not a fresh random key per run, as in v1), because invites and saved rooms pin the host's Ed25519 key. The forwarder in local mode keeps its own transport key.

Binding the two keys of a device: a device proves its Ed25519 key by sending it inside its Noise-authenticated join message, signed: `Sign(ed25519, "squadvoice e2e v2 id" || x25519_pub)`. Whoever checks it knows the same device holds both.

## 11.6 The member list (signed roster) and epochs

- The host keeps the **member list**: for each member, the user ID (u8, as today), the device X25519 and Ed25519 public keys, the name, and flags (server-muted, deafened, sharing...).
- Every change creates a new **epoch** (u32, increasing). The host signs `(room ID, epoch, member list)` with its Ed25519 key and sends the signed list to every member through the pairwise channels (so names stay hidden from the forwarder).
- A member accepts a list only if it is signed by the pinned host key and its epoch is higher than the last one. Members never trust the forwarder's view of who is in the room for keys; the forwarder's user IDs are used only for routing.
- **On every epoch change that removes a member**, every remaining member creates a new room sender key and sends it, pairwise, to every member of the new list. **On a join**, the same happens (so the newcomer cannot read packets captured before). Receivers keep the previous epoch's keys for **5 seconds** so nothing breaks while keys travel. The removed member never gets a new key.
- The forwarder in relay mode also gets the routing part of each change (user IDs and their transport keys, server mutes, removals), as a command from the host's authenticated session, and stops routing to removed members at once.

## 11.7 The private relay

### Claiming (owner)

1. On the server: `squadvoice-relay init`. It creates the relay key and prints two things:
   - the **relay address** `SQR1-…` (Crockford base32: relay X25519 public key, the public address and port, checksum);
   - a **claim code**: 16 Crockford characters (80 random bits), valid for **10 minutes**, usable once.
2. In the app: **Add a relay** on the home screen (or **Settings → Hosting → Add a relay**), paste both. The app does a Noise handshake with the relay (pinned from the address) using a PSK derived from the claim code. The relay stores the device's X25519 and Ed25519 keys as **owner** and deletes the claim code.
3. From then on the relay accepts the owner only by its static key (Noise `IK`, PSK zero, static key must equal the owner key).
4. Lost device or new Windows install: `squadvoice-relay reset-owner` over SSH prints a new claim code. The old owner is forgotten.

### Who can talk to the relay

| Who | Proof | Gets |
|---|---|---|
| Owner | Noise static key = owner key | Create the room, manage invites, admit, remove, rules |
| Invited person | Noise PSK = invite secret (an invite created by the owner on this relay) | The waiting room only, until the owner allows |
| Remembered member | Noise static key in the owner's remembered list on the relay | Rejoin without invite (if the owner allows remembered members) |
| Anyone else | none | **Nothing.** No reply of any kind |

- **Silent by default:** every handshake carries mac1 keyed by the relay public key (as v1 does for hosts). Without the relay address, nothing is answered and no curve operation runs. With the address but without a valid PSK or a known key, the handshake fails and nothing is answered either. A port scan sees a UDP port that does not answer, which it cannot tell from a filtered one.
- **Invites on a relay:** the owner's app creates the invite (secret, ID, expiry, uses) and registers it with the relay over the owner session. The relay keeps it until it expires, is used up or revoked. The relay knows invite secrets: they only open the waiting room, never content.
- **Approval stays with the owner:** a waiting person is shown to the host with the safety code; nothing reaches the waiting person until the host allows.
- **One room per relay, always open** for remembered members (section 11.7.1). When the owner disconnects or restarts for an update, the room simply continues; the owner takes over again on return.
- **Stored on the relay** (`/var/lib/squadvoice-relay`, mode 0700): relay key, owner keys, remembered members, active invites, room rules. Never content and never a room's name, but the names of remembered members and of people allowed once, which the owner signs into the registry and the guest passes (7.10).
- **Limits:** handshakes per IP and global (as v1), unconfirmed sessions, members per room (default 16), total forwarding bandwidth (configurable), per-member packet rates (as v1). Invalid packets are dropped before any expensive work.
- **Logs:** start, stop, owner claimed, room opened and closed, counts. No names, no content, no IP addresses unless the operator starts the relay with `--log-ips`.
- **Platforms:** a Linux `amd64` binary and a Docker image, built by the release workflow. The binary is listed in `SHA256SUMS.txt` and has a build provenance attestation; the Docker image is pushed for stable releases only. The one-command installer `install-relay.sh` is published with each release (12.2), listed in `SHA256SUMS.txt` and attested. No ARM build (owner's decision, 2026-12-16; the code is portable) and no Windows build.

### 11.7.1 The room without its owner (relay mode)

- **Member registry:** the owner keeps a list of **remembered members** (everyone allowed with "Allow and remember"): identity keys, name, and a per-member switch "can join without me" (on by default). The owner signs it with the device Ed25519 key, with a version number (u32, increasing), domain `"squadvoice e2e v2 registry"`. The relay and every member store the newest version they have seen.
- **Room rules:** who can share the screen, who can play music, the video upload limit, and the lock, signed by the owner the same way (`"squadvoice e2e v2 rules"`, own version number). The relay enforces them; members check them.
- **Joining while the owner is away:** the relay admits a connection only if its key is in the newest registry with "can join without me" on. Invites cannot be used while the owner is away, and nobody can be admitted who is not in the registry.
- **Who is who without the owner:** members do not need a host-signed session list. Each member opens a pairwise channel (Noise KK) with each other connected member and checks the peer's identity against the owner-signed registry. Sender keys travel only through these channels, bound to the sender's user ID, so a relay that swaps user IDs only causes decryption failures.
- **Rekey without an authority:** each member rotates its own sender key whenever the set of peers it sends to changes (someone joins or leaves the session), and sends the new key only to registry members it has verified. A member who leaves cannot read what is sent after.
- **Allow once (both modes):** a person allowed once may stay as long as they want, with no time limit, and may reconnect after a network drop. Once they **leave** (Leave, closing the app, or not being back within the normal reconnect window of 2 minutes after a crash or network loss), the permission is gone for good: coming back needs a new invite and a new approval. This is stricter than v1, where an allowed-once person could rejoin until the host restarted.
  - In local mode everything ends when the host leaves anyway.
  - In relay mode the owner's app gives the person a **guest pass** signed by the owner (room ID, pass ID, an issue number from the owner's counter, guest identity, and the name the owner approved; domain `"squadvoice e2e v2 guest pass"`, layout in 2.15.6). The issue number lets the registry's minimum kill old passes for good (2.14). The relay and the members accept the guest with it while the owner is away, so the guest can keep talking with the others. The relay ends the pass when the guest leaves and refuses it afterwards; members who saw the guest leave also refuse it.
- **What needs the owner:** new invites, approving new people (including "Allow once"), kicks, "mute for everyone", stopping someone's share or music, and editing the registry or the rules. While the owner is away, members still have their own controls (volume, "mute for me", deafen).
- **When the owner connects:** the owner's app becomes the room authority again (section 11.6): it signs a session list that also includes guests with a pass.
- **Removing a remembered member:** the owner removes them from the registry, and any guest pass they hold ends with it (the registry that removes them is pushed first). The owner does this in the room or in Settings, from any place with the relay reachable. The relay disconnects them at once and refuses them from then on; the other members get the new registry, check it, and rotate their keys.
- **Old registries:** members and the relay never accept a lower version than the newest they have seen. A malicious relay cannot forge a registry; it could withhold the newest one from a member who never saw it (section 11.11).

### 11.7.2 Existing remembered members (migration from v1)

- A v1 remembered member has only an X25519 key in the host's `members.json`. When that device first connects with v2, it proves its new Ed25519 key inside the authenticated Noise session (the binding of section 11.5). The host's app sees the X25519 key is remembered and adds the member to the signed registry **without approval and without a safety code check again**.
- In local mode a v1 saved room already pins the host's X25519 key, so the v2 app connects with it and learns the host's Ed25519 key from the host's signed binding: **no new invite** is needed.
- **Moving a room to a relay:** while remembered members are connected, the owner's app sends them the relay address, signed by the owner's Ed25519 key. Their apps update the saved room and use the relay from then on. Members who were not connected get it the next time they connect to the owner, or use a new invite.

## 11.8 Invites (`SQ2`)

`SQ2-<Crockford base32>` with:

| Field | Notes |
|---|---|
| mode | local or relay |
| forwarder X25519 public key | the host's forwarder key (local) or the relay key (relay) |
| host Ed25519 public key | the room authority; pinned by the member |
| host device X25519 public key | for the member's pairwise channel to the host (in local mode it can equal the forwarder key's owner, but is a separate field) |
| room ID | 8 random bytes chosen by the host |
| secret | 32 bytes, the transport PSK for the waiting room |
| candidates | as v1 (local: the host's addresses; relay: the relay's addresses) |
| checksum | as v1 |

v1 apps cannot read `SQ2` codes and say the code is invalid. A v2 host or relay answers a mac1-valid v1 Init with a one-byte "update required" message, so an old app can say why (the reply is smaller than the request, so there is no amplification).

## 11.9 Content sealing

### Room content (voice, music, track data, member state)

- Sealed with the sender's room sender key for the current epoch, and signed with the sender's device Ed25519 key.
- Signature: 64 bytes, Ed25519 over the label `"squadvoice e2e v2 sig"`, the stream type, the routing header and the key ID, counter and ciphertext (exact layout in 2.11.2). The receiver takes the verification key from the member list entry (hosted mode) or the registry entry or guest pass (away mode) whose X25519 key the pairwise channel proved, never from the packet. It checks the packet in this order: key lookup, replay window (read only), AES-GCM open, signature; only a packet that passes all of them moves the replay window. A packet from someone who holds the room key but is not the sender fails the signature.
- Per-packet key and nonce: `key = HKDF(sender key, "squadvoice e2e v2 content" || stream || epoch || key ID)`, `nonce = stream type || 64-bit packet counter` (the counter never repeats for one key; a new epoch gives a new key).
- **AAD = the routing header**, so the forwarder cannot change it without the receiver noticing.
- Routing header (in the clear to the forwarder only; the transport layer hides it from the network): message type, sender user ID (set by the forwarder, checked against the key the receiver uses), epoch, key ID, stream epoch, sequence number, and the few flags the forwarder needs (end of talkspurt, retransmit, keyframe request routing).
- Overhead per packet: **23 bytes** of seal (key ID 1, counter 6, 16-byte tag), a **64-byte signature**, plus the 4-byte epoch in the clear header: 91 bytes more than v1. For voice at 50 packets/s the seal and signature add about 35 kbit/s, and the whole stream is about 36 kbit/s more than v1. On the wire a talking stream takes about 79 kbit/s at Low, 87 at Medium and 99 at High (v1: 43, 51 and 63), of which the signature is 25.6 kbit/s. Negligible for video.

### Screen shares

- A share gets its own **share key**, created by the sharer for each share epoch.
- A member who presses Watch asks the sharer over the pairwise channel; the sharer sends the share key only to members on the signed list who asked. The forwarder still routes video only to watchers, as in v1.
- When a watcher stops watching or leaves, the sharer rotates the share key (with a keyframe), so a former watcher cannot read further frames even if packets reach it.
- The host cannot read a share it does not watch.

### Things the forwarder still does

NACK caches, retransmits, pacing, keyframe request throttling, rate limits, server mute (drop), stopping a share or music on the host's order, the data meter: all work on headers and sizes, without content.

## 11.10 What changes for users

- **Host on this PC** (local mode): works as today, now end to end. The app explains the risks before the first time: guests see your IP address; a port is opened on your router (only with your permission; the app asks the first time); it does not work behind CGNAT or a full-tunnel VPN (detected and shown).
- **Host on a relay**: pick a saved relay. Invites carry the relay's address. Members connect to the relay; nobody's home port is opened.
- **Safety codes** now come from the device keys: first 5 bytes of SHA-256(`"squadvoice sas2"` || host Ed25519 key || member Ed25519 key || member X25519 key), shown on both sides as today. They work the same in both modes, and a relay cannot change them.
- **Everyone must update.** v1 and v2 apps cannot share a room. The in-app updater makes this one click. Remembered members move over by themselves (section 11.7.2); people allowed once need a new invite.

## 11.11 Known limits

- **Metadata:** the forwarder (and so the relay operator) sees IP addresses, timing and sizes, so who talks when, and when shares and music run. Hiding this needs padding and cover traffic, out of scope.
- **Members cannot impersonate each other.** Room content uses shared symmetric sender keys, so every member who holds a sender's key can read that sender's packets. Each packet is also signed by the sender's device key (11.9), so no member can make packets that verify as another member. The forwarder and outsiders hold no key and cannot make such packets either. The signature costs 64 bytes per packet. What remains is the trust in the host for identities, below.
- **Availability:** a relay or host can drop traffic; encryption cannot prevent that.
- **Trust in the host for identities:** members trust the host's signed list for who is who (verified once by safety code). A malicious host could add a member, but that member is visible in the list to everyone.
- **What a member already received** stays readable to that member after removal.
- **Denial of service by flooding** a link is not prevented.
- **Guest passes end by the owner's registry:** the owner lists the passes it ended (a kick, a guest that left, a guest it gave up on) in the signed registry, so a malicious relay cannot bring such a guest back to anyone that has the newer registry. Until then (a guest that vanished without saying so, and a member that has not received the registry) it could let the guest back in. It cannot create a pass, and the guest gets only what members send to the room.
- **No moderation while the owner is away.** Remembered members can only be removed by the owner. A member who misbehaves while the owner is away can be muted by each listener for themselves.
- **Registry withholding:** a malicious relay cannot forge the registry or the rules, but it could keep showing an older (validly signed) version to a member who has never seen the newer one, until that member meets the owner or another member who has it.
- **Minimum of passes:** the registry's minimum (2.14) kills old passes for good, but only as far as the registry reaches. A member that never received a registry with the minimum still refuses only the passes it knows as ended.
- **A withheld list is noticed, a withheld registry is not.** A member that sees the owner's newer registry drop a listed person waits 2 s for the owner's list and then works as if the owner were away (2.15.1). Nothing comparable tells a member that a registry it holds is old.
- **A member cut off from the owner and from every other honest member** can keep an old list, because nothing reaches it that shows the list is old (2.15.7).

## 11.12 Roadmap

Each phase is one pull request with tests; none is merged without the owner's approval.

| Phase | Content | Done when |
|---|---|---|
| 0 | This design | Approved |
| 1 | `internal/e2e`: device Ed25519 key, signed member list, signed member registry and room rules, pairwise Noise IK/KK channels, sender and share keys, sealing with header AAD, epoch and grace handling, replay protection | Test vectors, fuzzing of every parser, tests for tampering, wrong key, replay, removed member, old epoch. No change in app behaviour |
| 2 | Protocol v2 in local mode: blind forwarder, all content end to end, watcher-only share keys, rekey on join and removal, `SQ2` invites, "update required" reply, update restart and resume with keys | All existing end-to-end tests pass on v2, plus: the forwarder holds no content key; a non-watcher cannot read a share; a removed member cannot read after removal; bandwidth and CPU measured |
| 3 | `squadvoice-relay` (Linux only): claim code and owner, silent mode, invite registry, signed member registry and rules, one always-open room, members without the owner, limits, logs without content, Docker image, release workflow | Relay tests in-process and in a Linux container in CI; strangers get no reply |
| 4 | App in relay mode: add relay (address and claim code), host on relay, members via relay, reconnects, host update over relay | End-to-end tests with a real relay process |
| 5 | UI: host mode choice with risks, relays in Settings → Hosting, UPnP permission and switch, CGNAT and VPN detection, network status, docs | Screenshots reviewed; docs updated |
| 6 | Hardening: security review of phases 1 to 4, beta release (`v2.0.0-beta.N`, installed by hand; the updater ignores prereleases), test with friends in local mode, and in relay mode once a server exists | Issues fixed |
| 7 | Release `v2.0.0` | Everyone updated |

Decisions taken (owner, 2026-12-13): the relay forwards for everyone (SFU); in local mode a room lives only while the host is connected, and in relay mode the room is always open to remembered members (owner's change, same day); v1 apps cannot join v2 rooms; a beta round before the release; relay builds for Linux only; one owner per relay, others only by invite; remembered v1 members move over without approval; no co-hosts; allow once lasts until the person leaves, with no time limit, in both modes; no independent external review. At the time of these decisions, no relay server exists yet: phases 3 and 4 are tested with a local Linux container, and a VPS is needed only for the real-world test in phase 6.


## 11.13 Implemented in phase 2 (local mode)

Phase 2 is done: protocol v2 in local mode, content end to end, `SQ2` invites, watcher-only share keys, update restart and resume, migration of v1 remembered members and saved rooms. The relay (phases 3 to 5) did not exist yet at this phase, so the signed registry and rules are only maintained, not used. The wire formats are in [02-protocol.md](02-protocol.md), the threat model in [07-security.md](07-security.md). Deviations from the design above:

- **Share keys use the share class and the sharer's own epoch counter.** A share key (`ClassShare`) is a separate key per sharer, seals video and share sound, and is named by the roster epoch at the moment it was made plus a key ID that counts up with each replacement. It goes only to members who sent a `WatchRequest`; the sharer replaces it when a watcher stops (`WatchStop`, sent three times), has not asked for 6 s (a lost stop), or leaves the member list, at most every 400 ms, and forces a keyframe. A watcher takes a share key only from a sharer it asked, and a new watcher also asks the viewer for a keyframe when the key arrives. Before phase 2's step B the sharer gave the key to everyone on the list and replaced it on every epoch.
- **Room keys have key ID 0 and a new random key on every epoch**, also when only a name changed or a member restarted (the host starts a new epoch when a listed member opens a new pairwise channel to it, because a restarted member has new keys). No key is stored; a restart never reuses one.
- **`ByeRestart`.** An update restart says Bye with the reason `restart` (`4`), so an "allow once" admission survives the restart for the reconnect window; a plain `leave` ends it at once. The host's resume file keeps those still present.
- **MusicInfo name fallback.** The forwarder repeats the player's last sealed application name in every MusicInfo. A receiver that already opened that exact copy cannot open it again (replay protection), so it keeps the name it opened last for that player and stream epoch.
- **Track data after a join.** The forwarder caches the newest sealed copy of the track data, which a newcomer cannot open. After every new room key the player seals all track data again (three polls in a row), and the forwarder passes on the first three copies of each new key epoch of each piece at once.
- **Names only in the signed list.** The forwarder's roster carries no names; the Init payload's name field is reserved and zero.
- **Pairwise datagrams** are limited to 100 a second (burst 100) per session, not the 50 of the first plan, because a join sends a handful of handshakes and keys to every member.
- **v1 saved rooms.** The member opens a bootstrap channel (Noise IK with an empty room ID, since a v1 room has no room ID), the host answers a `HelloRequest` with a `HostHello` (its Ed25519 key, the binding to its device key, the room ID), the member checks the binding against the pinned device key, pins both, and the room is saved with them. Nothing else is accepted on a bootstrap channel.
- **Registry and rules** are kept by the host (`hostdocs`): the registry holds remembered members that have a known signing key (the newest 64), a name (`Member` if empty) and the flag "can join without the owner" (on by default, stored inverted in `members.json`); the rules mirror the share and music policies, the video limit and the lock. Versions come from counters in `room.json` that are stored ahead of use, so a crash or a lost file cannot repeat a version; the signed documents are in `registry.sig` and `rules.sig` and travel in the resume file. Guest passes came with phase 4 (2.15.6).
- **No UI for the per-member "can join without the owner" switch** yet (it matters only with a relay). The switch came with phase 5 (11.16).


## 11.14 Implemented in phase 3 (the private relay)

Phase 3 is done: `squadvoice-relay` (Linux amd64, Docker image), its owner control messages, persistence, limits, CI and release. The operator's guide is [12-relay.md](12-relay.md); the wire formats are in [02-protocol.md](02-protocol.md) section 2.13. The Windows app's relay mode is phase 4: the owner-side library `internal/relayctl` and the in-process harness `internal/relay/relaytest` exist so that phase 4 only wires them into the app. Deviations from the design above:

- **Claim handshake.** Noise IKpsk2 mixes the PSK in only after the first message, so a PSK alone cannot make a wrong code fail silently. The claim Init therefore carries a 32 byte claim proof (derived from the code) in the reserved bytes of its payload (mode 2), and the relay answers only a matching proof. The relay stores the derived PSK and a hash of the proof, never the code.
- **No separate guest-pass Init mode.** A guest reconnects in member mode; the relay finds the pass by the transport key. The pass is handed over with the "allow once" decision, not in the Init.
- **Host in Status.** The "no host" value is `0`, as before; the owner's user ID is announced only while the owner is connected.
- **Owner messages** are reliable by sequence numbers and acknowledgements (UDP), and signed documents travel in chunks of at most 1000 bytes (a full registry is about 6.5 KB). The relay sends its state (status, waiting room with user IDs and transport keys, invites without secrets, members) at least every 2 seconds.
- **"Allow and remember"** admits the person for the run; the owner then pushes a registry that holds them. Until then the admission is like "allow once" without a pass.
- **When the owner leaves**, people waiting for a decision are sent away, and remembered members whose switch "can join without me" is off are disconnected; guests with a pass and members with the switch on stay. A kick bans the key until the relay restarts (bans are not persisted; the owner removes the member from the registry for good).
- **One place for the owner.** While the owner is away the room holds at most `max members - 1` other people, so the owner can always come back (the roster cannot hold more than 16).
- **Lock** keeps out new people (invites); remembered members and guests already admitted can still join.
- **`reset-owner` and a running relay.** The command writes the new claim file and removes the owner's files; a running relay checks the claim file every second and closes its room. An interrupted `reset-owner` is finished by the next start.
- **Verification is injected.** `internal/server` still links no end-to-end code; signature checks are done by `internal/relay` (`server.RelayCrypto`).
- **Bandwidth cap** limits what the relay sends (`--max-mbps`); the bucket drops video and music before voice.
- The relay binary is not built for Windows; its packages are portable so that the tests run on every development machine.

## 11.15 Implemented in phase 4 (the app in relay mode)

Phase 4 is done: the Windows app claims a relay, hosts its room on it, joins relay rooms, and the members run the room without the owner. The rules of the room without its owner (modes, who is accepted, epochs and keys, document gossip, guest passes, RelayMove) are in [02-protocol.md](02-protocol.md) section 2.15 and the checklist in 7.10. The UI is phase 5; the engine API is `Engine.Relays`, `ClaimRelay`, `ForgetRelay`, `HostOnRelay`, `AnnounceRelayMove` / `StopRelayMove`, `SetMemberCanJoinWithoutOwner` and the snapshot fields `HostMode`, `RelayRoom`, `OwnerAway`, `HostView.Relay` and `HostView.Members[].CanJoinWithoutOwner`. Deviations from the design above:

- **Keys of the room without its owner use their own epoch space** (top bit set, a counter per member and run), and the key IDs stay 0; the design said a member rotates its own key whenever its peers change, which is what happens, but it did not say how the epochs stay unique and ordered across the owner's two states. A member holds the old key for 5 seconds after a switch across the spaces (`Keyring.AddSwitch`).
- **Make before break.** A new key is announced to the peers 250 ms before it seals (at once when the change removes a peer that is still connected, so it reads nothing more). Measured with a speaker that never pauses: the longest time without an opened voice packet at a listener was one packet interval (about 21 ms) at both transitions, over loopback.
- **Finding the peers (Intro).** The design said members open Noise KK channels to every connected member; KK needs the peer's key, which the forwarder does not give. Each member announces its own transport key to every user ID in the forwarder's roster (a hint a handshake proves or refutes).
- **The guest pass carries the name** the owner approved (format change, new vectors). The relay therefore also sees that name (it already sees the names in the registry).
- **PassEnd** and **ended passes in the registry**: a guest that leaves tells the members and the owner, so they end its pass at once; the owner ends the passes of kicked guests and of guests that left and signs them into the registry (at most 64, the newest), so that members who did not see it, members that join later or restart, the owner's own app after a restart and the relay all refuse them. The registry format changed for it (2.14).
- **Fresh key at once** when the send set becomes empty or somebody the owner's last list held is not verified when the owner leaves; the 250 ms hold is bounded to one second in total.
- **Relay restart** makes members reconnect: a relay that stops says Bye reason 5 (relay stopped), not "host closed".
- **Phase 3 fix**: a person allowed and remembered was admitted "for the run" for good, so the switch "can join without the owner" could not drop them when the owner left; the registry alone admits a remembered member now.
- **One room ID per owner.** `ClaimRelay` registers the room ID of the owner's room (the same one the local room uses), so moving a room to a relay needs no new ID, and an owner has one room. A relay claimed for another ID (the room file was replaced) must be claimed again.
- **Names while the owner is away** are the registry's (or the pass's); while the owner is present they are the names in the owner's member list, as before. A name two people share gets a number in each member's view.
- **Per-person volume** (`config.UserKey`) is stored per host key; a room that moved to a relay has a new key, so those settings start again.

## 11.16 Implemented in phase 5 (the screens, and a safer way to open the port)

Phase 5 is done: no protocol change. The user guide is [05-user-guide.md](05-user-guide.md) (5.2), the security checklist 7.11, the app side of claiming 12.5.

**Part A, the router port (`internal/nat`, `internal/server`, config).**

- Setting `portMapping` (`""` not asked, `on`, `off`); nothing is sent to the router unless it is `on`, while hosting it can be changed without touching the room (`Server.SetPortMapping`), and an update restart never waits for a question. `NATConfig.DisableUPnP` is gone: the default of a server is not to touch the router, and tests that want it pass fakes (`nat.MapConfig.Gateway`, `UPnPSearch`).
- UPnP: the permanent lease only after error 725, the owner of an external port is asked first (never overwritten, next port), the description is `SquadVoice`, leftovers are recorded in `portmap.json` and removed later, failed renewals retry (1, 2, 5 minutes) and a lost mapping starts the search again. Every renewal also asks the router for its internet address again, so new invites follow a home address that changed.
- PCP (RFC 6887) and NAT-PMP (RFC 6886) clients for the default gateway (UDP 5351, no new dependency; the gateway comes from `GetAdaptersAddresses` through `golang.org/x/sys`, only on Windows). PCP first, NAT-PMP after UNSUPP_VERSION or silence, then UPnP; the UPnP search runs concurrently, but exactly one mapping is made.
- `NetworkStatus` has `PortMap` (off, not asked, searching, mapped by PCP, NAT-PMP or UPnP, failed with a reason, lost), `PortMapMethod`, `PortMapWarn`, and `Problem()` (CGNAT, VPN).
- **Random port** (`randomPort`, `Store.SetRandomPort`): one port from 20000 to 59999 chosen once and stored as the port; off goes back to 7788.
- Nothing new is sent to any outside service.

**Part B, the screens (`internal/ui`).** Host asks where the room should live; the choice is remembered (`hostOn`: `""`, `pc`, or a relay ID); the port question; Add a relay; Settings → Hosting (relays, moving a room, the router port, a random port); the host panel (a Relay card or the Network card, the switch Can join without me); the owner-away line, "hosting on <relay>", and the once-only note when the owner leaves a relay room. Claiming, hosting and the other backend calls run off the UI goroutine with a visible busy state. The engine keeps a saved room's label, its place in the list and the per-person volumes when a room moves to a relay (`config.Store.MoveHostPrefs`).

Deviations from the design and the phase text:

- **CGNAT and VPN.** The design said "differs from the STUN address" means CGNAT. A full-tunnel VPN makes the two differ as well, and the older VPN check was exactly that comparison. The result: a private or shared (100.64.0.0/10) router address is CGNAT whatever STUN says (a VPN does not change what the router reports), and a public router address that differs from STUN keeps the VPN message (which also names a second router). Without a mapped address (no permission, or failed) nothing can be said.
- **PCP is tried before UPnP, and a silent gateway costs about two seconds** before NAT-PMP and UPnP are used (three tries each, 250 ms doubling).
- **UPnP leftover cleanup does not delete what it cannot verify.** A router that cannot answer "who holds this port" gets no blind delete of a leftover; the mapping ends with its lease and the record is dropped. A permanent mapping does not end by itself, so its record is kept (up to 30 days) and checked again at later starts.
- **The owner-away line** reads "This room is open without its owner" (the member side does not know the room's name while the owner is away).
- **The claim code leaves the field at once** when **Claim** is pressed, also if the claim fails, so a retry means pasting it again. The relay address and the code fields show dots.
- **Rooms saved before a move keep their place** because `LastJoined` is no longer changed by the move.
- **Settings → Hosting order.** The room rules (while hosting) come first, then the router port, the network, the relays and the move, so that the host panel's **Room settings** row still lands on them.

## 11.17 Implemented in phase 6 (hardening)

Phase 6 is the security review of phases 1 to 5, with the fixes, and the hardening of the release and the relay. The review and what stays accepted are in 7.13. The wire changes are in [02-protocol.md](02-protocol.md) (2.4.5, 2.5.3, 2.9.2, 2.9.7, 2.12.3, 2.13.3, 2.14, 2.15), and the checklists in 7.5, 7.9, 7.10 and 7.11. The protocol version stays 2, but the formats of the registry and of the guest pass changed. An app of phase 5 and a relay of phase 6, or the other way round, cannot read each other's registry or guest passes, and a relay claimed by a build from before phase 6 must be reset and claimed again (12.6, 12.10). Deviations from the design above and from the earlier phases:

- **Cookies against handshake floods.** The host answers a busy stranger with a cookie and does no curve work for it until the stranger proves its address (2.5.3). This was not in the design.
- **Roaming token.** A session that moves to a new address gets no bulk data (screen share video and sound, music) until it proves the address with a token (2.9.7).
- **Issue numbers and the minimum for guest passes.** A pass carries an issue number, and the registry carries a minimum; passes below it are dead for good. The owner keeps its passes in `guestpasses.json`. The registry grew by 4 bytes for the minimum and is at most 6995 bytes. The pass grew by 4 bytes and is 151 to 182 bytes (2.14, 2.15.6).
- **A withheld list** is noticed after 2 s, and only the owner's own registry is evidence for it (2.15.1). A member keeps the old list only until then.
- **No key twice.** A device that lost its state is not given a key it had before, and a device whose key the member may not give any more gets a new key at most once a second (2.12.3, 2.15.5).
- **Names** are compared by a look-alike key, and cleaned of the invisible characters that the earlier cleaning missed. Names signed by an older version stay readable (2.9.5).
- **Init timestamps** are never sent lower or equal to the last one; the client keeps the last value in `init-stamp`, so a clock that goes back does not lock the device out (2.7).
- **Video size guard** is applied to every SPS before the decoder sees the access unit. A refused access unit does not rebuild the decoder (7.7, docs/08).
- **Release.** The signing key is used only in the **sign** job, which is a job of its own (the build job never sees it). The release workflow pins its actions by commit and the relay image's base images by digest, and Dependabot checks the Docker image as well as Go modules and the actions (6.9, 7.9).
- **UPnP** requests are confined to this PC's networks and to the same host as the device description; the time and lease limits are bounded (7.11).
- **reset-owner** fails closed: while the relay has an owner, an unreadable claim file closes the room (12.6).
- **Oversized datagrams** are read with a buffer that takes any size, so a stranger cannot stop a receive loop (2.1, 7.5).
- **Roaming of a screen share** cannot be used to send it to a third party (2.9.7).
- **A new document transfer** on the relay replaces an unfinished one of the same kind (2.13.3).
