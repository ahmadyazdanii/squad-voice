# Security Policy

## Supported versions

Only the latest release of SquadVoice receives security fixes. Please check that you are on the latest release (see the [Releases page](https://github.com/ahmadyazdanii/squad-voice/releases)) before you report.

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

Known limits described in [docs/07-security.md](docs/07-security.md#76-known-limits) are design decisions, not vulnerabilities. Examples include the host being able to hear all audio and participants seeing the host's IP address.

## Testing

Only test against your own rooms, with your own devices. Do not test against rooms, hosts, or people you do not control.
