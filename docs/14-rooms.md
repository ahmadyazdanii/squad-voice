# 14. Several rooms on one relay (design)

Status: all six phases of 14.8 are implemented. The app has the screens for several rooms (14.15), and the app turns on the engine's switches (14.13), so an owner can create rooms. Released in 2.2.0. The app's engine was run against the relay's container image, updated from 2.1.3 on the same data; there was no independent security audit. A relay released before 2.2 holds one room (11.7, 12.1). This chapter lets its owner create several, each with its own members, invites and rules. Where the implementation differs from this design, see 14.9 to 14.15. The user's description is in [05-user-guide.md](05-user-guide.md#515-several-rooms-on-one-relay).

## 14.1 Requirements

1. **Complete isolation (the owner's requirement, 2026-12-23).** A person who was not invited to a room cannot see that it exists, enter it, or get any access to it. Being a member of one room gives nothing in another.
2. One relay, one owner, one UDP port, up to 8 rooms (operator setting `--max-rooms`), up to 16 people per room.
3. Each room has its own members, invites, bans, guest passes, share and music policy, video limit, lock and capacity.
4. Members on 2.1.x can join any room with an ordinary invite. Only the relay and the owner's app need the new version.
5. The existing room keeps its address, members, invites and rules.
6. The owner can approve people for any room without being in it.

Not in scope: several owners or moderators, several rooms hosted on the owner's own PC at once, adding a member of one room to another without a new invite, being in two rooms at once.

## 14.2 The idea: a room is a key

A relay's X25519 key already is the room, as far as a member is concerned: it is in the invite, it is the Noise static key, and every Init's mac1 is made with it. So **every room gets its own key pair**, random and independent of the others. A member's app sees a relay with one room, as today.

- Room keys and room IDs come from the system's random source. They are never derived from the relay key, from each other, or from a counter: a member must not be able to compute or guess another room's key.
- The key in the `SQR1` address stays the key of the **first room**. Claiming and room management (14.5) use it.

```
UDP port ── mux ─┬─ room 1 (relay key)   members, invites, rules, sessions
                 ├─ room 2 (own key)     members, invites, rules, sessions
                 └─ room 3 (own key)     ...
```

Inside the relay each room is its own `server.Server` with its own state and locks. There is no shared table of people, and no code path takes a room as a parameter that a member can choose. Isolation is the default, not a check that could be forgotten.

## 14.3 What rooms share, and how it is kept from leaking

| Shared | Risk | Rule |
|---|---|---|
| Socket | A packet reaches the wrong room | Init: goes to the room whose key verifies mac1 (at most 8 keyed hashes). Data: goes to the room that owns the session ID, and opens only with that session's key |
| Session IDs | The same ID in two rooms | One allocator for the relay; an ID maps to exactly one room |
| Handshake limits | Flooding one room keeps people out of another | Each room has its own buckets; a larger relay-wide bucket bounds total work |
| Bandwidth (`--max-mbps`) | One room's screen share starves another's voice | Voice of every room goes before video and music of any room; what is left is shared equally among the rooms that want it |
| Worker queues, locks, disk writes | One busy room delays another | Per room. A room never waits for another room's lock or disk write |
| Failure | A panic or damaged file | A damaged room file stops the relay from starting, as today: it never continues with an empty state |

Rules that must hold, each with a test:

- **I1.** A key that is a member of room A gets **no reply of any kind** from room B, whatever it sends: Init in every mode, Data with B's session IDs, a cookie request, another protocol version. The answer is the same as for a room that does not exist.
- **I2.** An invite, guest pass, registry, rules document or relay move of room A is refused in room B, also when replayed by the relay itself. They are signed with the room ID; room IDs on a relay are unique.
- **I3.** "Remember", "allow once", ban, mute, kick and lock in A change nothing in B.
- **I4.** No message sent to a member names, counts or hints at another room. Only the owner's management session gets the list.
- **I5.** Load in A (handshake flood, full bandwidth, slow disk) does not disconnect anyone in B or stop B's voice.
- **I6.** A deleted room is silent at once, its key is erased from disk, and a new room never reuses its key or ID.
- **I7.** Room logs and the status file hold counts only: no room name and no room key.

### What isolation cannot hide

- All rooms are on one server, so they have the **same IP address and port**. Two people who compare their invites can tell that both rooms are on that server. Hiding this needs a second address.
- The owner's identity key is the same in all rooms. A person invited to two rooms knows both have the same owner. A person in one room learns nothing from it.
- Someone who is in rooms A and B is recognisable to others who are also in both (one device identity).
- The relay's operator sees all rooms, as pseudonymous keys (11.3).

## 14.4 Storage

The first room keeps today's files in the data directory. Other rooms live in subdirectories with the same file set, mode 0700:

```
/var/lib/squadvoice-relay/
  relay.key config.json owner.json claim.json      relay and first room
  registry.sig rules.sig invites.json passes.json  first room
  rooms/<32 random hex>/
    room.key room.json registry.sig rules.sig invites.json passes.json
```

- **No migration step**, and going back to 2.1.x still runs the first room.
- Creating: the room is written to a temporary directory, synced, then renamed. Deleting: renamed to a `.deleted` name first, then erased; the next start finishes an interrupted deletion.
- Every room's documents are verified against the owner's key and the room's ID at start.
- `reset-owner` removes **all** rooms before it removes the owner file. A new owner never inherits a room. Fail closed closes every room.

## 14.5 Managing rooms

A new handshake mode, `ModeManage` (3), sent to the first room's key and accepted only from the owner's static key. A manage session is not a member: it has no place in a roster and does not make the owner "present" in the first room. An older relay does not answer it, and the app then says that the relay needs an update.

| Message | Contents |
|---|---|
| CreateRoom | request ID, new room ID, capacity. Answer: the room's public key |
| DeleteRoom | room ID |
| ListRooms | room IDs, public keys, member and waiting counts, document versions |

- CreateRoom is idempotent per room ID, so a lost answer creates no second room.
- The first room cannot be deleted, only locked and emptied: its key is the relay's address.
- **Names** (14.14). The relay never sees a room name. The owner's app keeps it, and gives it to members end to end as a new signed document (room ID, version, name) that members pass to each other like the registry. 2.1.x clients must ignore the unknown message type and show no name; a test against a 2.1.3 client checks this.

### Approving people while the owner is elsewhere

Today a relay accepts an invite only while the owner is in that room, and the owner checks the person's safety code over a pairwise channel inside it. The owner's app will hold a manage session **per room it is not in**, to that room's own key:

- The waiting person sees the owner as usual and opens the pairwise channel to it. The relay carries pairwise messages between the manage session and waiting people only.
- The members see the owner as away, and the room keeps running by the rules of 11.7.1.
- An approval is a registry entry ("Allow and remember") or a guest pass ("Allow once"). Both already work while the owner is away.

**Settled by a prototype:** a 2.1.3 guest gets from "waiting" to "admitted" this way, without the owner ever joining the member list, if two things hold. The relay names the manage session's reserved user ID as the owner to waiting people (without it the guest opens no channel). And the owner's side hands the guest its signed registry or guest pass and sees a receipt before it admits it (without that the guest shows "connected" but nobody gives it keys). Guests need no update.

## 14.6 The app

- One state per room instead of one per app: members, epoch counters, registry and rules versions, guest passes, share and music policy, video limit, lock. Today `members.json`, `room.json`, `guestpasses.json` and the policies in the settings serve every room the user hosts. The existing files become the first room's.
- **Per room, not per app, matters for isolation:** with one shared `members.json`, remembering a person in room A would put them in room B's registry. This must be separated before the app can create a second room.
- A relay's card on the home screen lists its rooms. The sheet of a room has enter, invite, rename and delete; members and rules are managed inside the room; **New room** makes another one. Deleting asks for confirmation and says how many people lose access.
- Requests from all rooms appear in one place, each with its room name. The safety code dialog names the room, so that a person is not admitted to the wrong one.
- An invite is always made for one named room, shown next to the code.

## 14.7 Tests

By [13-testing.md](13-testing.md): virtual time, `memnet`, seeds.

- One test per rule I1 to I7, in both directions. I1 compares every datagram the relay sends, not only the result.
- A matrix that takes every message type a member can send and sends it from A at B.
- Fault injection for the mux (wrong room for a session, one shared limiter, one shared member list): a test must fail for each.
- Fuzzing for the new messages and the room directory loader.
- The first room of a data directory made by 2.1.3 starts unchanged, with a 2.1.3 client.

## 14.8 Phases

Each is its own pull request with tests and a security review.

1. This design.
2. Relay: mux, room directories, per-room limits, fair bandwidth, reset over all rooms.
3. Manage session: create, delete, list.
4. App: per-room state, still one room visible.
5. Approving and managing rooms the owner is not in (after the prototype in 14.5).
6. Screens, user guide, a test build, then release 2.2.0 on the owner's approval.

No phase before 6 lets a user create a second room, so a partly built version never offers rooms that are not isolated.

## 14.9 Where the relay differs from this design (phase 2)

**A limit of I1.** I1 holds for everyone who does not have room B's public key: the relay sends them nothing. Someone who has B's key and is not a member of B (a person removed from B, or one whose invite ran out) gets no answer to an Init either, with two exceptions that a relay with one room already has: a busy room answers with a cookie reply, and an Init of another protocol version gets "update required". Both are sent before the sender's identity can be read, so membership cannot be checked first. They tell such a person that B's key is still served, not who is in it. Removing this needs a new key for the room, which means new invites for everyone.

| Difference | Reason |
|---|---|
| Each room has its own receive queue (1024 datagrams per socket); the mux never calls into a room | A room that waits for its lock or disk would otherwise hold the socket for all rooms |
| The relay-wide handshake bound is twice one room's limits, and each room keeps a small reserve of its own (20 proven and 2 unproven Inits per second) | With a shared bucket alone, floods on several rooms could leave nothing for the others |
| `room.json` holds a hash of the owner's keys | A 2.1.x `reset-owner` and claim on the same directory knows nothing of `rooms/`; the new owner must not inherit the rooms. The relay refuses to start until they are removed (`reset-owner`) |
| `retired.json` in the data directory lists deleted room IDs (at most 10000; after that no room can be created). `reset-owner` keeps it | I6: an ID is never reused, also after a restart |
| A saved room whose ID is in `retired.json` is erased at start and never runs | Its deletion was interrupted after the ID was retired |
| A deleted room's files, key included, are removed, not overwritten | Overwriting a file does not reliably erase it on the storage under a server |
| `--max-rooms` is 1 to 32 and counts the first room. Lowering it removes no room. `--max-members` caps every room | |
| `status.json` has a room count only when there is more than one room. Log lines do not say which room they are about | I7 |
| A datagram that no room takes is dropped by the mux and counted by no room | It belongs to none |

## 14.10 Where the manage session differs from this design (phase 3)

The formats are in 2.13.5.

| Difference | Reason |
|---|---|
| The app cannot always say "the relay needs an update". A relay older than room management and a relay that does not take this device for its owner (also one without an owner) are equally silent. The client only tells them apart from a relay that cannot be reached, by asking for "update required" (2.13.5) | Requirement 1: a refusal would be an answer to somebody who is not the owner. An app that knows it is the owner (its ordinary session says so) can name the update |
| The session carries no Ping and no Bye; empty payloads keep it alive | It carries manage messages and nothing else |
| ListRooms is answered in pages of 22 | 32 rooms do not fit a datagram |
| A delete whose room is gone but whose files could not all be erased is answered OK and logged | The room is deleted and the next start erases it; a repeated request would be answered OK anyway |
| Manage requests have a goroutine of their own, not the one for owner messages | A reset-owner holds the lock of the rooms and waits for the latter, so a request that needs that lock must not run there |
| The timestamps of manage Inits are a table of their own, kept in memory like the other | One device dials ordinary and manage sessions; neither may look like a replay of the other |

As with every Init, after a restart of the relay someone who recorded one of the owner's manage Inits can send it again and be sent a Response, which they cannot read or use (the timestamps are not saved).

## 14.11 The app's room state (phase 4)

`internal/hostroom` holds one `Room` object per hosted room: its members, room ID and counters, signed documents, guest passes and policies, bound to one directory. The engine takes all of them from the room it hosts. The lock stays where it was: in the room's signed rules and in the running host or relay session.

| Storage | Contents |
|---|---|
| Data directory and settings | The first room, in the files and settings of 2.1.3. No migration |
| `rooms/<room ID in hex>/` | A further room: `members.json`, `room.json`, `policies.json`, and once hosted `registry.sig`, `rules.sig`, `guestpasses.json` |
| `relays.json` | Per relay, the list `rooms`: room ID, public key and name of each further room |

| Difference or decision | Reason |
|---|---|
| A further room's directory is named by its room ID, not at random | The app finds it from the relay's list, and checks that `room.json` holds that ID |
| In a further room a damaged, foreign or unreadable file is an error of that room, the signed documents included. A missing signed document or pass list is not (a room that was never hosted has none) | A further room never starts over empty. The first room keeps the behaviour of 2.1.3, where an unusable signed document is replaced |
| The owner's volume and mute settings of a further room are kept under that room's key. The first room and the room on this PC share those kept under the device key, as before | Muting a person in one room must not mute them in another |
| With nothing hosted, the members and policies shown and changed are the first room's | As before. Further rooms get their own screens in phase 6 |
| Forgetting a relay deletes the local directories of its further rooms. The first room's files stay | The room keys go with the entry, and claiming the relay again needs `reset-owner`, which removes the rooms on the relay |
| A new claim of a saved relay keeps its list of further rooms | Nothing is deleted on a guess. After a `reset-owner` those rooms are dead; phase 5 compares the list with the relay's (ListRooms) |
| After an update restart the app returns to the room the resume file names. A name that is neither the relay's first room nor one in its list restores nothing and changes no file | The resume file of 2.1.3 names the first room |

**Going back to 2.1.3.** The first room works. 2.1.3 ignores `rooms/` and the `rooms` list in `relays.json`, but drops that list the next time it writes the file (claim, rename, forget or move of any relay). The directories and the rooms on the relay remain; the app loses the public keys and the names. The keys can be read from the relay again (ListRooms); the names cannot.

## 14.12 Where approving from outside differs from this design (phase 5)

The formats and rules are in 2.13.5. The client library is `relayctl.Approver`; the engine uses it (14.13).

| Difference or decision | Reason |
|---|---|
| The manage session is told of the waiting list on a change and when it asks, not every 500 ms like the owner's session | Less traffic for a session that may be open for hours in many rooms |
| The manage Response still carries user ID 0. The reserved ID shows only in the Status of waiting people | The client needs no ID of its own, and the message is as before |
| The reserved ID is the highest free one | Members get the same IDs with or without a manage session |
| A request to manage rooms on a further room is dropped without a reply; the client sees "no answer" | A refusal would be a new message, and there is nothing to say |
| With the owner connected to the room, the manage session reaches nobody | One "owner" at a time: the guest has one channel |
| There is one manage session per room, and a new one replaces it. So the Approver of the first room also offers its session for managing rooms, and two devices with the owner's key would keep replacing each other | As decided for phase 3 |
| A manage session that is closed says so (ManageClose) | Who waits is told at once instead of after the silence timeout. A relay that does not know the message ignores it |
| The Approver signs nothing; the caller signs through a callback and undoes an approval that failed | The members, passes and version counters are the app's |
| If an answer is lost for good, a failed approval cannot say whether the relay did the step. It reports that something was issued, and the caller takes it back | Guessing the other way could leave an entry nobody meant |
| The pairwise framing moved to `internal/pairframe` | The member client and the Approver share it |

## 14.13 The engine (phase 5)

The engine itself has no screens; the screens use it (14.15). The app turns the switches on: `cmd/squadvoice/main.go` sets `RoomCreation`, which also watches the rooms the owner is not in. It offers: `RelayRooms`, `Requests`, `Approve`, `DenyRequest`, `CreateRoom`, `DeleteRoom`, `RenameRoom`, `RefreshRooms`, `CreateInviteFor`, `RevokeInviteFor`, `HostRoomOnRelay` and `RelaysDamaged`. Changes are told the same way as other engine changes.

- **Switches, both off by default in the engine.** `OutsideApproval` watches the rooms the owner is not in. `RoomCreation` allows new rooms and implies the first. Without the screens a watched room would let guests wait for an owner who cannot see them, so the screens turn it on (the app sets `RoomCreation`, see above).
- While on, every room of every saved relay has an Approver, except the one hosted on this PC. Entering a room stops its Approver without a word, so that who waits stays. Leaving a room with people waiting starts the Approver before the owner's session ends.
- A room that does not answer is tried again after 1, 2, 4 seconds and so on, at last once a minute.
- `Requests` includes the room the owner is in (`Here`), so that there is one list (14.6). Deciding about such a request goes the old way.
- A new room's ID is saved before the relay is asked. Creating a room of the same name finishes it. The relay's list never finishes or deletes anything by itself; it only marks rooms this PC lacks, or the relay lacks.
- A damaged `relays.json` is renamed to `relays.json.bak` (then `.bak2`, ...), never over an older copy.
- A waiting guest now opens a new channel when the owner's session is replaced (client library). Without that, an owner who entered a room a second time did not see who waited.

### Approving, and crashes

Before anything is signed, a record goes to `approvals.json` in the room's directory. A person becomes a member in `members.json` only after the whole approval succeeded. A record that is still there is taken back: first in the room's files, then by sending the registry to the relay. Nobody else is approved in that room until that is done, also when the owner is in it. The record stays until the relay has confirmed.

| The app stops | Remember | Allow once |
|---|---|---|
| Before the record | Nothing happened | Nothing happened |
| After the record, before signing | Nothing to take back | Nothing to take back |
| After signing, before the relay has it | A newer registry without the person is sent | The pass is ended and the registry sent |
| After the relay has it, before the person confirms | The relay keeps the person in its registry until the app runs again and sends the newer one | The same with the pass |
| After the person was let in, before the record is removed | The person is removed again and sent away | The pass is ended and they are sent away |
| After the record is removed | The approval stands | The approval stands |
| While taking back | It is done again; an equal registry is accepted | The same |

### Differences from the design and limits

| Difference or limit | Reason |
|---|---|
| Deleting a room that the relay does not confirm changes nothing on this PC | The room may still exist |
| A person who may only join with the owner present cannot be remembered from outside (once still works) | An approval from outside must not change that switch |
| Taking back "allow once" ends every pass of that person in that room | One person, one decision |
| Forgetting a relay also forgets what was still to be taken back on its further rooms | Their keys go with it |
| Claimed relays share the first room's files (as before), so another relay may briefly get a registry that is taken back a moment later | The first room is one room on every relay |
| A relay gives up on a waiting person after its waiting timeout, however often the owner comes and goes | As before |
| A guest on an older version who waits while the owner enters a room a second time is not listed there until they join again | The fix is in the client library |

## 14.14 The room's name

Members see the name the owner gave the room. The formats and the rules of who gets it are in 2.14 of the protocol.

| Topic | Behaviour |
|---|---|
| Which name | The first room: the owner's own name for it, never the relay's label. A further room: its name. A room without a name, and a room hosted on this PC, has none |
| Where it goes | Signed by the owner, member to member over the pairwise channels, like the registry, so that a member who comes while the owner is away learns it. Never to the relay, a log or an error text |
| Who gets it | People who are admitted. Somebody who waits does not |
| Renaming | In the room: the members get the new name at once. From outside: when the owner is next in the room |
| Storage | Owner: `roomname.sig` in the room's directory. Member: `nameDoc` of the saved room in `rooms.json`, so an older name is not taken after a restart either |
| The app | `Snapshot.RoomName`; the room's title shows it, and without one what it showed before |
| Versions | 2.1.x ignores the message. A newer member in a room with an older owner shows no name, or the last one it saved from a newer owner |

Limits:

- An approval from outside does not hand over the name: the person still waits when the documents go to them, and afterwards the manage session cannot reach them. They learn it from another member, or from the owner in the room.
- A person who was removed keeps the names they were given. As with keys, a member that has not yet seen the newer registry may still send them a newer one while the owner is away.
- If the owner's saved relays are lost, the name is too. Members keep showing the last one until the owner names the room again.

## 14.15 The screens (phase 6)

The screens are in `internal/ui` (`home.go`, `newroom.go`, `roomsheet.go`, `rooms.go`, `relayui.go`, `requests.go`, `host.go`, `hostpanel.go`, `settings_pages.go`). The user's description is in [05-user-guide.md](05-user-guide.md#515-several-rooms-on-one-relay). They follow 14.6, with these differences:

| Difference | Reason |
|---|---|
| Members and rules are managed by entering the room. The sheet of a room has no member list and no rules; the host panel and **Settings → Hosting** show them for the room the owner is in | Each room has its own state (14.6), and the room the owner is in is the one that can change its members |
| Invites made outside a room can be listed and revoked only inside that room. The sheet of a room makes invites for that room | An invite is listed by the room that made it, and only while the owner is in it |
| The question before deleting a room or removing a relay from a sheet takes no click for the first 0.5 s (`confirmGuard` in `roomsheet.go`) | The second click of a double click must not delete anything |
| A card takes no click for the first 0.7 s after it appears (`cardGuard` in `requests.go`) | The second click of a double click, or a click meant for a button the card pushed away, must not admit somebody |
| A request is announced from the tray also while the window is minimized, not only when it is closed | A minimized window shows no card, so the balloon is the only sign |
