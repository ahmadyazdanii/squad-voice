<div align="center">

<img src="assets/icon/icon.png" alt="SquadVoice icon" width="112">

# SquadVoice

**Private, lightweight voice chat for your gaming squad. One friend hosts, everyone else joins. No accounts, no central server.**

[![Latest release](https://img.shields.io/github/v/release/ahmadyazdanii/squad-voice)](https://github.com/ahmadyazdanii/squad-voice/releases/latest)
[![CI](https://github.com/ahmadyazdanii/squad-voice/actions/workflows/ci.yml/badge.svg)](https://github.com/ahmadyazdanii/squad-voice/actions/workflows/ci.yml)
![Platform: Windows 10/11](https://img.shields.io/badge/platform-Windows%2010%2F11-blue)

### [**Download SquadVoice.exe**](https://github.com/ahmadyazdanii/squad-voice/releases/latest/download/SquadVoice.exe)

[All downloads and release notes](https://github.com/ahmadyazdanii/squad-voice/releases)

</div>

> [!IMPORTANT]
> **Windows only** (Windows 10/11, 64-bit). There is no macOS, Linux or mobile version, so everyone in the room needs Windows. SquadVoice uses Windows audio (WASAPI) and other Windows features directly.

## Screenshots

<div align="center">

| Room | Home | Host |
|:---:|:---:|:---:|
| <img src="docs/images/room.png" alt="Room view with the user list and voice controls" width="260"> | <img src="docs/images/home.png" alt="Home screen with Host and Join options" width="260"> | <img src="docs/images/host.png" alt="Host view with the invite manager" width="260"> |

</div>

## Features

- One portable `.exe`. No installation and no administrator rights needed.
- Host from your own PC, for up to 16 people.
- Low overhead for games: pure Go, native UI, and the screen redraws only when something changes.
- Opus CBR at 20, 28 (default) or 40 kbps, selectable in **Settings → Voice**, with a jitter buffer and loss recovery.
- Voice activation or push-to-talk.
- Global hotkeys. Defaults: `Ctrl+Shift+M` mute, `Ctrl+Shift+D` deafen, `Mouse4` push-to-talk.
- Per-user volume and local mute.
- Noise suppression: AI (default, also removes keyboard clicks and other sudden noise, runs locally), Standard, or Off. Automatic gain control.
- Mic test.
- Host controls: mute, kick, and lock the room.
- Runs in the system tray. Closing the window keeps SquadVoice running; right-click the tray icon and choose **Quit** to exit.
- Automatic reconnect.
- Screen sharing, as a secondary feature: share one window or monitor with the room. Viewers opt in. Up to two shares at once. The sound of the shared window, or of the computer without SquadVoice for a screen, can be shared as an option (off by default; Windows 10 version 2004 or newer). The host needs SquadVoice 1.2 or newer. Windows only.
- Music player: play the sound of one app (Spotify, a browser tab, a player) to the whole room as a member named Music player, with the track and cover, volume and mute for each listener, and the music lowered while people talk. Players need Windows 10 version 2004 or newer and a host with SquadVoice 1.3 or newer. Windows only.
- There is no text chat.

## Quick start

### Host

1. Open SquadVoice and click **Host a room**.
2. Allow the Windows Firewall prompt.
3. Go to the **Host** tab and click **Create invite**.
4. Send the invite privately to one friend.
5. When they join, compare the **safety code** with them over another channel, such as a call or a message. If the codes match, choose **Allow once** or **Allow and remember**. If they differ, click **Deny**.

### Join

1. Open SquadVoice and paste the invite from the host.
2. Click **Join**. You wait in the waiting room; you hear nothing and nobody hears you until the host lets you in.
3. Compare the **safety code** on your screen with the host's over another channel.
4. Wait for the host to allow you.

## Connection problems

| Problem | What to do |
|---------|------------|
| UPnP failed | Forward **UDP port 7788** to your PC on your router. |
| The host has a VPN on | Turn the VPN off while hosting, exclude SquadVoice from the VPN (split tunneling), or let someone without a VPN host. Guests can keep their VPN on. |
| Behind CGNAT, so port forwarding is impossible | Use an overlay VPN such as Radmin VPN, Tailscale, or ZeroTier. Its address is included in the invite automatically. |
| Invite rejected, or "Host unreachable" | Invites are single-use and expire after 1 hour by default. They are revoked when the host restarts. Ask the host for a new invite. |

## Windows SmartScreen

The executable is not code-signed, so Windows SmartScreen may warn you on first run.

- Click **More info**, then **Run anyway**, **only** for a file you downloaded from this repository's [Releases page](https://github.com/ahmadyazdanii/squad-voice/releases).
- To verify the download, compare its hash with the `SHA256SUMS.txt` file published with the release:

  ```powershell
  Get-FileHash .\SquadVoice.exe -Algorithm SHA256
  ```

- Do not turn off Windows security features to run SquadVoice.

## Security

- Noise `IKpsk2` handshake (`Noise_IKpsk2_25519_AESGCM_SHA256`) with mutual authentication and forward secrecy.
- AES-256-GCM for all voice traffic.
- Single-use, expiring invites.
- The host approves each newcomer, and both sides compare a safety code.
- No accounts and no telemetry. STUN servers are used only to learn your public IP address.

Known limits:

- **The host can access all audio and shared screens.** Encryption is hop-by-hop, not end-to-end, because the host relays the voice and any screen share.
- **Participants see the host's IP address**, which is included in the invite.
- **Metadata is visible.** Encryption hides content, not who talks and when.
- **Use headphones.** Echo cancellation is not included.

For the full threat model and design, see [docs/07-security.md](docs/07-security.md).

## Build from source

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

## Releases and versioning

SquadVoice uses [Semantic Versioning](https://semver.org/) with git tags. Pushing a tag such as `vX.Y.Z` builds the Windows executable and publishes it to [GitHub Releases](https://github.com/ahmadyazdanii/squad-voice/releases) automatically. See [docs/06-development.md](docs/06-development.md#69-releasing) for the release steps.

## Documentation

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

## Contributing

Bug reports and feature requests go through the [issue chooser](https://github.com/ahmadyazdanii/squad-voice/issues/new/choose). To contribute code, read [CONTRIBUTING.md](CONTRIBUTING.md). Report security vulnerabilities privately as described in [SECURITY.md](SECURITY.md). Everyone taking part must follow the [Code of Conduct](CODE_OF_CONDUCT.md).

## License and disclaimer

SquadVoice is free for **personal and other noncommercial use** under the [PolyForm Noncommercial License 1.0.0](LICENSE.md). You may use, modify, and share it for any noncommercial purpose.

**Commercial and enterprise use is not permitted.** The source is available, but because of this restriction it is not "open source" as the OSI defines it.

**No warranty, no liability.** SquadVoice is provided as is. As far as the law allows, the author is not liable for any damage arising from its use. You are responsible for how you use it, including following the laws that apply to you.

Third-party components keep their own licenses: see [THIRD_PARTY_LICENSES.txt](THIRD_PARTY_LICENSES.txt).
