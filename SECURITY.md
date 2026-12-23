# Security Policy

## Supported versions

| Version | Supported |
|---------|-----------|
| 2.x (latest release) | Yes |
| 1.x | No. Version 1 cannot talk to version 2 rooms, so everyone in the room should update. |

Only the latest 2.x release receives security fixes. The private relay (`squadvoice-relay`) and its installer (`scripts/install-relay.sh`) are supported at the same version as the app. Please check that you are on the latest release (see the [Releases page](https://github.com/ahmadyazdanii/squad-voice/releases)) before you report.

## Reporting a vulnerability

Please report security issues privately through GitHub's security advisories:

**https://github.com/ahmadyazdanii/squad-voice/security/advisories/new**

Do not open a public issue or pull request for a vulnerability.

Include:

- The SquadVoice version you tested.
- Steps to reproduce the problem.
- The impact you expect, for example what an attacker could read, join, or run.

Before you send the report, remove invite codes and IP addresses. Do not post them in the report either; describe them as "an invite" or "a host address" instead.

## Response

SquadVoice is maintained by a volunteer, so there is no guaranteed response or fix time. The maintainer will try to reply, confirm the issue, and coordinate a fix and release with you.

Please give the maintainer a reasonable chance to fix the issue before you disclose it publicly. This is coordinated disclosure. The project does not offer a bounty.

## Scope

In scope:

- The handshake and encryption.
- Joining a room without the host's approval.
- Impersonating another participant.
- Crashes or code execution caused by network data.
- Leaks of keys or IP addresses.
- The release pipeline.
- The private relay and its claim (the claim code and the relay address).
- `scripts/install-relay.sh`, including the firewall rules it adds on the server.
- Router port opening (PCP, NAT-PMP, UPnP).
- Isolation between the rooms of one relay: a person of one room getting any access to, or any answer from, another room (rules I1 to I7 in [docs/14-rooms.md](docs/14-rooms.md#143-what-rooms-share-and-how-it-is-kept-from-leaking)).

Known limits described in [docs/07-security.md](docs/07-security.md#76-known-limits) are design decisions, not vulnerabilities. Examples include the forwarder or relay operator seeing metadata (who is in the room, who talks, and when), and participants seeing the host's IP address when the room is hosted on a PC.

Rooms on one relay share its address and port, and someone invited to two of them can tell that one owner runs both. This is also a design decision; see [docs/14-rooms.md](docs/14-rooms.md#what-isolation-cannot-hide).

## Testing

Only test against your own rooms, with your own devices. Do not test against rooms, hosts, or people you do not control.
