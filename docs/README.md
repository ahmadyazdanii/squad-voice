# SquadVoice Documentation

SquadVoice is a voice chat application for friends who play games, with screen sharing as a secondary feature. It is a single Windows executable with both roles: one user clicks **Host**, and the others paste an invite and **join**. The host approves each newcomer with a safety-code check. All audio goes through the host, which forwards Opus packets without mixing or transcoding them. The priority is minimal impact on game FPS and ping. Up to 16 users are supported.

## Contents

| File | Contents |
|------|----------|
| [01-architecture.md](01-architecture.md) | Components, packages, dependencies, relay model, threading |
| [02-protocol.md](02-protocol.md) | Byte-exact wire format of protocol v2 (transport, sealed content, pairwise channels), invite code format |
| [03-audio-pipeline.md](03-audio-pipeline.md) | Capture and playback chains, gate, jitter buffer, WASAPI behavior |
| [04-implementation-plan.md](04-implementation-plan.md) | Implementation phases with checkboxes |
| [05-user-guide.md](05-user-guide.md) | Hosting, joining, approval, hotkeys, connectivity, troubleshooting |
| [06-development.md](06-development.md) | Build, test, and coding conventions |
| [07-security.md](07-security.md) | Threat model, identity, join flow, cryptography, hardening checklist, known limits, screen sharing and music player security |
| [08-screen-share.md](08-screen-share.md) | Screen sharing design: quality control, video messages, relay, loss repair, capture and codec, UI, settings |
| [09-music-player.md](09-music-player.md) | Music player design: one app's sound to the room, track data, relay and repair, ducking, UI, tests |
| [10-updates.md](10-updates.md) | In-app updates: signed releases, download rules, installing, keeping a call alive during an update |
| [11-e2e-and-relay.md](11-e2e-and-relay.md) | Design: end-to-end encryption and the private relay server (planned for v2.0.0) |
| [12-relay.md](12-relay.md) | The private relay server `squadvoice-relay`: install, claim, commands, stored state, limits, logs |
