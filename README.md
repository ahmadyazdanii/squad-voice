<div align="center">

<img src="assets/icon/icon.png" alt="SquadVoice icon" width="112">

# SquadVoice

**Private, lightweight voice chat for your gaming squad. One friend hosts, everyone else joins. No accounts, no central server.**

🎙️ Voice · 🖥️ Screen sharing · 🎵 Music player · 🔒 Encrypted

[![Latest release](https://img.shields.io/github/v/release/ahmadyazdanii/squad-voice)](https://github.com/ahmadyazdanii/squad-voice/releases/latest)
[![CI](https://github.com/ahmadyazdanii/squad-voice/actions/workflows/ci.yml/badge.svg)](https://github.com/ahmadyazdanii/squad-voice/actions/workflows/ci.yml)
![Platform: Windows 10/11](https://img.shields.io/badge/platform-Windows%2010%2F11-blue)

### [**Download SquadVoice.exe**](https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/SquadVoice.exe)

[All downloads and release notes](https://github.com/ahmadyazdanii/squad-voice/releases)

</div>

> [!IMPORTANT]
> **Windows only** (Windows 10/11, 64-bit). There is no macOS, Linux or mobile version, so everyone in the room needs Windows. SquadVoice uses Windows audio (WASAPI) and other Windows features directly.

## 📸 Screenshots

<div align="center">

<table>
<tr>
<td align="center" width="240"><img src="docs/images/home.png" alt="Home screen with Host and Join options" width="240"><br><sub><b>Home</b><br>Host a room or join one</sub></td>
<td align="center" width="240"><img src="docs/images/host.png" alt="Host panel with invites, room lock and room settings" width="240"><br><sub><b>Host panel</b><br>Invites, lock and room settings</sub></td>
<td align="center" width="240"><img src="docs/images/room.png" alt="Room view with the user list and voice controls" width="240"><br><sub><b>Room</b><br>Users and voice controls</sub></td>
</tr>
<tr>
<td align="center" width="240"><img src="docs/images/music.png" alt="Music strip showing the current track and cover" width="240"><br><sub><b>Music player</b><br>Track, cover and volume</sub></td>
<td align="center" width="240"><img src="docs/images/music-picker.png" alt="Picker listing the applications that are playing sound" width="240"><br><sub><b>Music picker</b><br>Choose the app to play</sub></td>
<td align="center" width="240"><img src="docs/images/share-picker.png" alt="Screen share picker with window and screen previews" width="240"><br><sub><b>Share picker</b><br>Choose a window or screen</sub></td>
</tr>
<tr>
<td colspan="3" align="center"><img src="docs/images/viewer.png" alt="Viewer window showing a shared screen" width="480"><br><sub><b>Viewer</b><br>Watching a screen share</sub></td>
</tr>
<tr>
<td align="center" width="240"><img src="docs/images/settings.png" alt="Settings home list, grouped into Voice, Sharing and App, with a search field" width="240"><br><sub><b>Settings</b><br>Grouped list with search</sub></td>
<td align="center" width="240"><img src="docs/images/settings-microphone.png" alt="Microphone settings page with the live level meter, devices and noise removal" width="240"><br><sub><b>Settings pages</b><br>Microphone, Speakers, Screen share, Music player, Shortcuts, Hosting, Data usage, General</sub></td>
<td></td>
</tr>
</table>

</div>

## ✨ Features

Host from your own PC, for up to 16 people.

### 🎙️ Voice

- Opus CBR at 20, 28 (default) or 40 kbps, selectable in **Settings → Microphone**, with a jitter buffer and loss recovery.
- Voice activation or push-to-talk.
- Noise suppression: AI (default, also removes keyboard clicks and other sudden noise, runs locally), Standard, or Off.
- Echo cancellation: on by default for speakers, so you do not need headphones. It removes what your PC plays (others' voices, music, game sound) from your microphone. Auto, On or Off in **Settings → Microphone**.
- Automatic gain control.
- Per-user volume and local mute.
- Mic test.

### 🖥️ Screen sharing

A secondary feature. Share one window or monitor with the room.

- Viewers opt in. Up to two shares at once.
- Quality presets: Auto, Low, Medium and High. Auto adapts to your connection.
- Optional sound, off by default. For a window, only that app's sound is shared. For a screen, the computer's sound is shared without SquadVoice.
- Sound needs Windows 10 version 2004 or newer.

### 🎵 Music player

- Plays the sound of one app (Spotify, a browser tab, a player) to the whole room, as a member named Music player.
- Shows the track and cover.
- Volume and mute for each listener.
- The music is lowered while people talk.
- The host decides who can play.
- Players need Windows 10 version 2004 or newer.

### 🎮 Made for gaming

- Low overhead: pure Go, native UI, and the screen redraws only when something changes.
- Voice has priority over video and music.
- Global hotkeys. Defaults: `Ctrl+Shift+M` mute, `Ctrl+Shift+D` deafen, `Mouse4` push-to-talk.
- Runs in the system tray. Closing the window keeps SquadVoice running; right-click the tray icon and choose **Quit** to exit.
- The tray icon shows your state: muted, deafened or talking.
- Automatic reconnect.
- Signed in-app updates that never restart you during a call without asking, and keep the room alive when the host updates.
- One portable `.exe`. No installation and no administrator rights needed.

### 🛰️ Private relay

- Host on your own PC, or on a small Linux (x86_64) server you run.
- The room stays open for remembered friends while you are away.
- Your home IP address stays private: guests see only the relay.
- Install it with one command; see [Run your own relay](#run-your-own-relay).
- Several rooms on one relay (planned for 2.2.0, not released yet). Each room has its own members, invites and rules, and people invited to one room cannot see or enter another. See [docs/05-user-guide.md](docs/05-user-guide.md#515-several-rooms-on-one-relay).

### 🛡️ Host controls

- Mute, kick, and lock the room.
- Choose who can share or play music.

### 📊 Data usage

- The **Data usage** page in **Settings** shows your upload and download rates.

*There is no text chat.*

## 🚀 Quick start

### Host

1. Open SquadVoice and click **Host a room**. The first time, choose where the room should live: **On this PC**, or **On a private relay** (a small server you run; the room then stays open for remembered friends also when you are away, and your home IP address stays private).
2. On this PC, SquadVoice asks whether it may ask your router to open a port; allow it or choose **Not now** (you can change it in **Settings → Hosting**). Allow the Windows Firewall prompt.
3. Click the crown button at the top of the room, click **Create invite**, then **Create & copy**.
4. Send the invite privately to one friend.
5. When they join, compare the **safety code** with them over another channel, such as a call or a message. If the codes match, choose **Allow** (remembers the device) or **Allow once** (until the person leaves). If they differ, click **Deny**.

### Join

1. Open SquadVoice and paste the invite from the host.
2. Click **Join**. You wait in the waiting room; you hear nothing and nobody hears you until the host lets you in.
3. Compare the **safety code** on your screen with the host's over another channel.
4. Wait for the host to allow you.

### Run your own relay

On a Linux (x86_64) server you control, run the installer as root:

```sh
curl -fsSL https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/install-relay.sh | sudo bash
```

The installer asks whether to run the relay as a systemd service (recommended) or in a Docker container. You can also download the relay binary and set it up by hand. Then paste the relay address and claim code in the app (**Host a room → Add a relay**, or **Settings → Hosting → Add a relay**). Details are in [docs/12-relay.md](docs/12-relay.md).

## 🔧 Connection problems

| Problem | What to do |
|---------|------------|
| The router did not open the port | Look at the **Network** card of the host panel. Forward **UDP port 7788** to your PC on your router, or host on a private relay. |
| The host has a VPN on | Turn the VPN off while hosting, exclude SquadVoice from the VPN (split tunneling), or let someone without a VPN host. Guests can keep their VPN on. |
| Behind CGNAT, so port forwarding is impossible (the host panel says so) | Host on a private relay, or use an overlay VPN such as Radmin VPN, Tailscale, or ZeroTier. Its address is included in the invite automatically. |
| Invite rejected, or "Could not reach the host" | Invites expire after 1 hour by default and can be used a limited number of times. They are revoked when the host restarts the app, except an in-app update restart (**Update now**), which keeps them. Ask the host for a new invite. |

## 🪟 Windows SmartScreen

The executable is not code-signed, so Windows SmartScreen may warn you on first run.

- Click **More info**, then **Run anyway**, **only** for a file you downloaded from this repository's [Releases page](https://github.com/ahmadyazdanii/squad-voice/releases).
- To verify the download, compare its hash with the `SHA256SUMS.txt` file published with the release:

  ```powershell
  Get-FileHash .\SquadVoice.exe -Algorithm SHA256
  ```

- Do not turn off Windows security features to run SquadVoice.

## 🔒 Security

- **End-to-end encryption.** Voice, music, screen share and track data are sealed between members with AES-256-GCM, and every packet is signed by the device that sent it, so no member can speak, share or play music as someone else. The host's forwarder, or a private relay, forwards sealed packets and holds no content key, so a relay cannot listen. The host, as a member, hears what every member hears, but cannot read a share it does not watch.
- Each hop to the forwarder uses the Noise `IKpsk2` handshake (`Noise_IKpsk2_25519_AESGCM_SHA256`) with mutual authentication and forward secrecy.
- Each device has its own identity key, and the host signs the member list.
- Single-use, expiring invites. The host approves each newcomer, and both sides compare a safety code.
- **Private relay (optional).** The room can live on a Linux server you run. Members do not see your home IP address, and remembered members can meet there while you are away.
- No accounts and no telemetry. STUN servers are used only to learn your public IP address.

Known limits:

- **Metadata is visible.** The forwarder or relay operator can see who is in the room, who talks, shares or plays music, and when, with IP addresses, packet sizes and timing. Content stays hidden.
- **Participants see the host's IP address** when you host on your PC, because it is included in the invite. A private relay does not expose it.
- **No independent external security review** has been made.
- **Echo cancellation is partial.** It needs a few seconds of speech to adapt, and very loud or distorting speakers are only partly covered. With headphones, keep it on Auto or Off.

For the full threat model and design, see [docs/07-security.md](docs/07-security.md).

## 🛠️ Build from source

Requirements: Windows, Go 1.27.5 or later. No C compiler is needed.

```powershell
git clone https://github.com/ahmadyazdanii/squad-voice.git
cd squad-voice
.\build.ps1
```

The result is `bin\SquadVoice.exe`. To run the tests:

```powershell
go test ./...
```

## 📦 Releases and versioning

SquadVoice uses [Semantic Versioning](https://semver.org/) with git tags. Pushing a tag such as `vX.Y.Z` builds the Windows executable and publishes it to [GitHub Releases](https://github.com/ahmadyazdanii/squad-voice/releases) automatically. See [docs/06-development.md](docs/06-development.md#69-releasing) for the release steps.

## 📚 Documentation

All documentation is in [docs/](docs/):

- [01-architecture.md](docs/01-architecture.md): components, packages, relay model, threading
- [02-protocol.md](docs/02-protocol.md): wire format and invite format
- [03-audio-pipeline.md](docs/03-audio-pipeline.md): capture and playback, gate, jitter buffer
- [04-implementation-plan.md](docs/04-implementation-plan.md): implementation phases
- [05-user-guide.md](docs/05-user-guide.md): hosting, joining, hotkeys, settings, troubleshooting
- [06-development.md](docs/06-development.md): build, test, conventions, releasing
- [07-security.md](docs/07-security.md): threat model, cryptography, known limits
- [08-screen-share.md](docs/08-screen-share.md): screen sharing design, quality control, relay, and UI
- [09-music-player.md](docs/09-music-player.md): music player design, capture, relay, repair, ducking, and UI
- [10-updates.md](docs/10-updates.md): signed in-app updates and how a call survives one
- [11-e2e-and-relay.md](docs/11-e2e-and-relay.md): design of end-to-end encryption and the private relay
- [12-relay.md](docs/12-relay.md): the private relay server `squadvoice-relay` (Linux): install, claim, limits

## 🤝 Contributing

Bug reports and feature requests go through the [issue chooser](https://github.com/ahmadyazdanii/squad-voice/issues/new/choose). To contribute code, read [CONTRIBUTING.md](CONTRIBUTING.md). Report security vulnerabilities privately as described in [SECURITY.md](SECURITY.md). Everyone taking part must follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## 📄 License and disclaimer

SquadVoice is free for **personal and other noncommercial use** under the [PolyForm Noncommercial License 1.0.0](LICENSE.md). You may use, modify, and share it for any noncommercial purpose.

**Commercial and enterprise use is not permitted.** The source is available, but because of this restriction it is not "open source" as the OSI defines it.

**No warranty, no liability.** SquadVoice is provided as is. As far as the law allows, the author is not liable for any damage arising from its use. You are responsible for how you use it, including following the laws that apply to you.

Third-party components keep their own licenses: see [THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt).
