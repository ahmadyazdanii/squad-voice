# 9. Music player

Any member can play the sound of one application on their PC (Spotify, a browser tab with SoundCloud or YouTube, a desktop player) to everyone in the room, like putting music on in the room. The room shows it as a special member named **Music player**. This chapter is the design; the wire format is in [02-protocol.md](02-protocol.md) (types `0x12` to `0x18`), the user view in [05-user-guide.md](05-user-guide.md) section 5.12 and the security notes in [07-security.md](07-security.md) section 7.8.

## 9.1 Overview

```
 player PC                              host (relay)                         listener PC
 app sound ---> appaudio (process       server: one musicStream,             jitter buffer 250-400 ms
                loopback, 48 kHz        ring of 128 frames,                  Opus decoder (stereo)
                stereo, 20 ms)          priority lane of the pacer           NACK, then PLC
   |  media (SMTC): title, artist,         |                                  ducking envelope
   |  cover (96x96 JPEG, <= 12 KB)         |                                  volume, mute -> mix
   v                                       v
 Opus 96/128/320 kbit/s ----> MusicAudioC2S ---> MusicAudioS2C ----> everyone except the player
 DTX after 1 s of silence    MusicState/Meta    MusicInfo/Meta        and deafened users
```

- One stream per room (`MaxMusic = 1`). While somebody plays, everybody else sees "<name> is playing music" and the music action explains that it is busy.
- The player does not hear the stream from the room (they hear the app directly: no echo). Deafened users are not sent it at all. A listener who muted the Music player tells the server (the `PingMusic` bit of the Ping is cleared), and then is not sent it either.
- Everybody hears it automatically (opt-out, unlike a screen share).

## 9.2 Packages

| Package | Role |
|---------|------|
| `internal/music` | `Player` (capture, encode, DTX, NACK ring, track poll), `Listener` (jitter buffer, NACK tracker, decode), `Ducker`, `Assembler` (track text and cover) |
| `internal/media` | System Media Transport Controls: now playing, transport buttons, cover re-encoding. Windows only, with stubs elsewhere |
| `internal/appaudio` | Per-process capture and session list (shared with screen share sound) |
| `internal/codec` | `MusicEncoder` and `MusicDecoder` (shared with screen share sound) |
| `internal/jitter` | The same buffer as voice, tuned with `NewWith` |
| `internal/proto` | `music.go, sealed.go`: messages, Caps bits and sealed framing |
| `internal/server` | `music.go` (policy, stream, MusicInfo), `music_relay.go` (relay, repairs, track data) |
| `internal/engine` | `music.go`: start and stop, listener state, mixing, host controls, `MusicView` |
| `internal/ui` | `music.go` (header action, picker), `musicstrip.go` (the music strip above the voice bar) |

## 9.3 Capture and encoding

The player picks an application from the list of audio sessions that are producing sound (`appaudio.ListSessions`, one entry per executable, SquadVoice itself never listed). The capture is `INCLUDE_TARGET_PROCESS_TREE` for that process (a browser's audio process is a child of the browser), 48 kHz stereo float, 20 ms frames.

Opus is `MusicEncoder` at 96, 128 or 320 kbit/s (Low, Normal, High; setting `musicQuality`, default Normal), constrained VBR, application AUDIO, no in-band FEC (CELT has none at these rates; loss is repaired by NACK). A frame is about 240, 320 and 800 bytes on average; the encoder buffer is `codec.MaxMusicPacketBytes` (1000 bytes, the protocol limit `MaxMusicAudio`), so a packet, also the first of a stream which can spike, never exceeds it. Voice and share sound keep the 400-byte limit and their own rates (the share sound stays at 96 or 64 kbit/s).

DTX: after 50 silent frames (1 s) the player sends the last frame with the `MusicDTX` flag and then nothing, so a pause in the app costs no traffic. The sequence number does not advance during DTX. The state message (once a second) keeps the stream alive.

## 9.4 Now playing

`internal/media` reads the session of the program through `GlobalSystemMediaTransportControlsSessionManager`:

- The manager comes from `RoGetActivationFactory` and the static `RequestAsync`. Asynchronous operations are polled through `IAsyncInfo` (no delegates). A worker goroutine with a locked thread in the MTA holds the manager.
- `GetSessions`, then `SourceAppUserModelId` is matched against the executable name (`media.Match`: the id contains the file name without `.exe`, in any case).
- `TryGetMediaPropertiesAsync` gives Title, Artist and the Thumbnail (an `IRandomAccessStreamReference`). The cover is opened with `OpenReadAsync`, wrapped with `CreateStreamOverRandomAccessStream` into an `IStream`, read, decoded (JPEG or PNG), cut to the centred square, scaled to 96 x 96 by averaging, and re-encoded as JPEG with the quality lowered until it is at most 12 KB (`media.Thumbnail`). A picture that does not fit or does not decode is skipped.
- `GetPlaybackInfo` gives the play state; `TryTogglePlayPauseAsync`, `TrySkipNextAsync` and `TrySkipPreviousAsync` are the player's buttons.
- Every interface ID and vtable slot was checked against the SDK headers (`windows.media.control.h`, `windows.storage.streams.h`, `asyncinfo.h`). Slot 0 to 2 are IUnknown and 3 to 5 IInspectable, so the first method of a WinRT interface is slot 6.

The player polls about once a second. When the title or artist changes it reads the cover (and tries a few more times while it is missing, because some players publish it late) and sends the track with a new version number. If the program has no media session, the title of its main window is used (`media.FromWindowTitle`: Spotify shows "Artist - Title", a browser shows the page title). If that says nothing either, the room sees only the application name. Music never depends on any of this.

## 9.5 Messages and relay

Details and byte layouts are in section 2.9.2. In short:

Since protocol v2 the audio, the application name, the title, the artist and the cover are sealed with the player's room sender key and signed with its device key. The server routes by the clear header, caches and repairs sealed packets, and never reads them. The listener checks and sanitizes the texts.

- `MusicState` (player, every second while playing, three times on stop): active flag, stream epoch, quality, application name. The server creates the stream from it and expires it after 3 s without one.
- `MusicInfo` (server to everyone): the player, epoch, quality and application name. On every change and every 2 s while music plays, and three times when it ends. A client treats 6 s without one as the end.
- `MusicMeta` (player) and `MusicMetaS2C`: the track text (title at most 96 bytes, artist at most 64, sanitized like names) and the cover in chunks of at most 1000 bytes with an index and count, tied together by a one-byte version. The server caches the current track data. A user who joins later gets it, and everybody gets it once more 3 s after a change in case a packet was lost. Limits: 2 text messages per second, 30 cover chunks per second.
- `MusicAudioC2S` and `MusicAudioS2C`: epoch, sequence, timestamp, flags, at most 1000 Opus bytes. Relayed to every admitted user except the player, deafened users and users who do not listen. Per player 100 packets per second, burst 50.
- `MusicNack`: both ways. A listener asks the server for frames; the server answers from its ring (the last 128 frames, 2.5 s, about 100 KB at 320 kbit/s) to that listener only, limited to 150 frames per second. The server asks the player for frames the uplink lost (each number at most twice), and the player answers from a ring of its own; those frames are then relayed to everybody.

The audio goes through the priority lane of the video pacer (the one share sound uses): it leaves before queued video and does not wait behind a keyframe, and the bytes still count against the aggregate budget so video pays for it. Voice never waits behind any of it.

The meter has a Music category. The server counts relayed music (and repairs and track data) as music traffic; clients count what they send and receive. The Data usage page shows it as its own row, and the voice figure is what remains.

## 9.6 Policy and control

- Host policy `musicPolicy`: everyone (default), only the host, nobody. Changing it stops a player who is no longer allowed (not sticky).
- The host can stop anyone's music (`StopMusic`). It is sticky until the player's client sends an inactive state, which it does when it learns why (the Caps reason is `3`).
- A user muted by the host cannot play, and muting ends the music.
- Caps: the music bits sit in the upper bits of the Caps `caps` field so that the message keeps its 6 bytes: bit 8 the server supports music, bit 9 this user may play now, bits 10 to 12 the reason. An old host never sends them; the music action is then disabled with "The host needs SquadVoice 1.3 for the Music player."

## 9.7 Listening

The `Listener` owns a stereo decoder and a jitter buffer of 13 to 20 frames (260 to 400 ms; the fixed part is 250 ms and the measured jitter adds to it). A missing frame is first asked for through `DueNacks` (after 12 ms for reordering, again after 90 ms, then given up on after two asks); what is still missing at playout time is concealed (PLC). A new epoch resets everything.

The engine mixes it in the render callback next to share sound, in stereo:

1. The listener is popped every frame, also while deafened or muted, so it keeps its pace.
2. The ducking envelope is stepped every frame. While a remote voice is audible (not muted, not deafened) the gain goes to 30 % (-10.5 dB) in 80 ms; 600 ms after the last voice it returns to 100 % over 200 ms. The gain is interpolated per sample. Setting `musicDucking` (default on) turns it off.
3. The volume (0 to 200 %) and mute of the Music player are applied, and the sum goes through the limiter with voice and cues.

Volume and mute are the listener's own and are kept per host in the per-user preference table under a key that cannot collide with a user name. Muting also tells the server to stop sending the music, saving the listener's bandwidth.

None of this allocates on the render thread or on the voice path; the existing allocation tests stay green.

## 9.8 UI

- The room header has a music note button next to the share button (same style; dimmed when music cannot be played, a click says why; lit while you play). The host's header also has the crown, so it has four buttons; the title gives way first.
- The picker sheet lists the apps that produce sound (icon from one of their windows, name, file, "Playing now"), a refresh button, the quality choice and **Start music**.
- The music strip sits above the voice bar while music plays: the cover (or a note tile), the title with a small equalizer that moves only while sound flows, and "Artist · <player>'s <app>" ("your <app>" for the player). A listener has a speaker button that opens a volume row above the strip (mute at the left, the percentage at the right) and closes it again. The player has previous, play or pause, next and stop buttons instead, and a thin accent border. The host who is not the player gets a stop button in the opened volume row, and **Stop their music** in the player's sheet. End and busy messages are notices at the top of the room list.
- The equalizer asks for frames only while the music is playing and the window is visible; nothing redraws when it is silent or minimized.
- Settings, Music player page (in the Sharing group, after Screen share): a Playing group with "Lower music while people talk" and the music quality. For the host, "Who can play music" is in the Room rules group of the Hosting page. Data usage has a Music row.
- The tray tooltip adds "Playing music" while you play, and the menu has **Stop music**.

## 9.9 Tests

- `internal/proto`: round trips, exact layouts, rejection of every malformed case, fuzzing, no allocations, Caps bits.
- `internal/server` (`music_test.go`): relay rules (everyone except the player, deafened users and users who do not listen), drop rules, single stream, policy, host stop and its stickiness, expiry, leaving player, track data relay and late joiners, limits, NACK service to the requester only, uplink NACK and repair relay, priority over video, meter counting.
- `internal/music`: the ducking envelope (80 ms down, 600 ms hold, 200 ms up), gap tracking, listener playout depth, NACK repair and concealment, player DTX, ring, track and cover, fallbacks; no allocations on the hot paths.
- `internal/media`: matching, window titles, cover re-encoding limits and rejection of hostile pictures.
- `internal/engine` (`music_test.go`): one player and three others over loopback with a synthetic source: the player does not hear the stream, a listener does (in stereo), a deafened one hears silence, ducking, volume and mute and their persistence, a second player is refused, host stop, policy, NACK repair under 5 % injected loss in both directions with voice flowing, app closed, pauses.
- `internal/ui`: screenshots of every state, header and picker behaviour, music strip controls, animation only while playing.
- Diagnostics (`SQUADVOICE_DIAG=1`) against the real system: `internal/media` lists the media sessions with title and artist, `internal/music` captures an active audio session for two seconds. They play nothing and write nothing.

## 9.10 Limits

- Only Windows 10 version 2004 or newer can play (process loopback capture); anyone can listen.
- Others have no remote control of the player's app.
- Without a media session of the app (some players and browsers do not publish one) the title comes from the window title, or the strip shows only the application name.
- A program that is paused for a long time disappears from the picker, because Windows closes its audio session; start it first.
