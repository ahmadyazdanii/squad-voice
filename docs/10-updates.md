# 10. Updates

SquadVoice can update itself from GitHub Releases. It stays a portable single `.exe`: there is no installer and no service. The updater is built so that a network attacker, or an attacker who only controls GitHub, cannot make it run a program they made. This chapter is the design. The security summary is in [07-security.md](07-security.md) section 7.9, and the release steps (signing, key rotation) are in [06-development.md](06-development.md) section 6.9.

## 10.1 What the user sees

- **Settings > General > Updates**: the current version, the switch "Check for updates automatically" (on by default), **Check now**, the result of the last check, and a note that only github.com is contacted. No identifier is sent besides the normal web request (the `User-Agent` is `SquadVoice/<version>`).
- **Outside a room**: a banner on the home screen, "SquadVoice 1.4.0 is ready", with **Restart to update**.
- **In a room**: a small dot on the settings gear and one line in the room, "Update ready", with **Update now** and **After I leave**. The app never restarts by itself while you are in a room.
- **Tray**: the menu shows **Restart to update** while an update is ready.
- **After I leave**: the update is installed when you leave the room (the app restarts two seconds later, unless you joined another room). If you quit from the tray instead, the files are swapped but the app is not started again; the next start is the new version.
- **Not writable folder** (for example `C:\Program Files`), or a release that needs a manual step (`minVersion`): the app says so and offers **Open page**, which opens the release page. It never fails silently.
- A **development build** (`version = dev`), a build without a trusted key, and a test instance started with `-data` do not update. Settings says why.

## 10.2 The check

Schedule: 30 seconds after start, then every 6 hours plus or minus a random 30 minutes. Never two at once. After an error the wait doubles (10 minutes, 20, 40, up to 6 hours). The `ETag` of the answer is kept, so an unchanged release costs a `304`. GitHub rate-limit answers (`Retry-After`, `X-RateLimit-Reset`) lengthen the wait.

1. `GET https://api.github.com/repos/ahmadyazdanii/squad-voice/releases/latest` with `Accept: application/vnd.github+json`. Drafts and prereleases are ignored.
2. The release must have the assets `update.json`, `update.json.sig` and `SquadVoice.exe`, each exactly once, by exact name, and each asset URL must be exactly `https://github.com/ahmadyazdanii/squad-voice/releases/download/<tag>/<name>`. The tag must look like `vMAJOR.MINOR.PATCH`.
3. Download `update.json` (at most 16 KB) and `update.json.sig` (exactly 64 bytes).
4. **Verify the signature before reading any field** (section 10.3).
5. Check the fields: `schema` is 1, `product` is `squadvoice`, `version` is a stable semantic version **strictly greater** than the running one, `tag` is `v` plus the version and equals the release tag, `asset` is `SquadVoice.exe`, `size` is at most 64 MB, `sha256` is 64 lowercase hex digits, `published` is an RFC 3339 time, and `minVersion` (if present) is a version.
6. If the folder of the program is not writable, or the running version is older than `minVersion`: stop here and offer the release page.
7. Download `SquadVoice.exe` to `SquadVoice.update.tmp` next to the program, hashing while it streams. The size must equal the signed size exactly and the SHA-256 must equal the signed hash. On any difference the file is deleted.
8. Sanity check: the file starts with `MZ`, is a PE32+ (64-bit) file for this machine type, and has the Windows GUI subsystem.
9. **Self-test**: run it with the hidden flag `--update-selftest`. It must print `squadvoice-selftest <version>`, with the version of the manifest, and exit 0 within 10 seconds. The flag is handled before anything else in `main`: no window, no socket, no file.
10. Only now is the update "ready".

## 10.3 Signing

`update.json` is written by `tools/signrelease` in a fixed form, with the fields in this order and no extra whitespace:

```json
{"schema":1,"product":"squadvoice","version":"1.4.0","tag":"v1.4.0","asset":"SquadVoice.exe","size":12345678,"sha256":"<64 hex>","published":"2026-12-01T10:00:00Z","minVersion":""}
```

The signature is Ed25519 over the bytes `"squadvoice-update-v1\n"` followed by the exact bytes of `update.json`. The prefix separates update signatures from any other use of the key. The updater refuses a manifest whose bytes are not exactly the canonical encoding of what they say (extra spaces, a different order, duplicate or unknown fields), so one manifest has one byte string.

The public keys are in `internal/update/keys.go` as a list (`trustedKeysB64`). A signature by any key of the list is accepted, which allows key rotation (see [06-development.md](06-development.md)). A build with an empty list cannot update and says so.

## 10.4 Network rules

- HTTPS only; plain `http` is refused, also on a redirect (a downgrade).
- The first request must go to `api.github.com` or `github.com`. Redirects may go only to `github.com`, `objects.githubusercontent.com` or `release-assets.githubusercontent.com`, port 443, no user name. **Every hop is checked**; at most 5 redirects.
- The normal Windows certificate check (TLS 1.2 or newer), the system proxy setting, a 10 second connect timeout, and 5 minutes at most for each file.
- Size limits: the API answer 1 MB, `update.json` 16 KB, the signature 64 bytes, the program 64 MB and equal to the signed size.
- Rate: in a room the download is limited to 2 MB/s and uses small reads, so it cannot hurt the voice. Outside a room it is not limited.

## 10.5 Installing

Only after the user chose it:

1. The staged file is hashed again and compared with the signed size and hash (it could have been changed on disk after the check).
2. The running `SquadVoice.exe` is renamed to `SquadVoice.exe.old` (Windows allows renaming a running program; an older `.old` is deleted first), and the staged file is renamed to `SquadVoice.exe`.
3. If in a room, the resume file is written (section 10.6).
4. The new program is started with the same arguments plus `--updated-from <old version>` and, in a room, `--resume <token>`. If it exits within 1.5 seconds, everything is rolled back (the old program is renamed back) and the message "The new version did not start, so nothing was changed." is shown; the room is untouched.
5. The old process hands over and exits. The new process waits for the single-instance lock of the old one (up to 20 seconds).

If any step fails, the steps before it are undone and the reason is shown. The new program deletes stale `SquadVoice.update.tmp` files at start, and deletes `SquadVoice.exe.old` after it has run for 60 seconds. **Recovery**: if a new version crashes at every start, `SquadVoice.exe.old` is still next to it. Rename it back to `SquadVoice.exe`.

## 10.6 A call survives an update

**Guest, Update now.** The app saves a resume file (the room id and the time) and restarts. The new process rejoins that saved room as a remembered member. This works even if the host admitted you "once", because the host still runs and keeps you admitted for this run. The screen shows "Updating… rejoining". The room itself is untouched. Your own mute, deafen, screen share and music come back too (see "What comes back for you" below).

**Host, Update now.** The room is kept alive:

1. Before the restart the app writes a resume file with: the keys admitted for this run ("Allow once"), the active invites with their secret, expiry, uses left and reservation, the lock, the server-muted keys, the banned keys, the sharing and music policies and the upload limit.
2. The server sends a `HostRestarting` message (`0x19`, see [02-protocol.md](02-protocol.md)) three times and stops **without** the normal "host closed" goodbye.
3. The new process hosts again, on the same port and with the same device identity, and restores the state. If the room lives on a private relay, it hosts again on the same saved relay: the resume file holds the relay's id and the room's saved state, and the room stays open meanwhile. Clients reconnect within seconds, without new invites and without being approved again.
4. Guests show "Host is updating — reconnecting…" and keep trying for up to 3 minutes (the normal limit is 2 minutes).
5. The host's own mute, deafen, screen share and music come back the same way as for a guest (see below). The share and music of guests resume by themselves after they reconnect.

**What comes back for you.** This applies to a guest and to a host who press **Update now**:

- **Mute and deafen** are restored exactly. They are applied before the new process joins or hosts the room, so no audio is sent while you were muted. If the saved state cannot be read, you come back muted (the safe side). A mute you change during the restart itself is kept too.
- **Your screen share** resumes on the same window or display, with the same quality, cursor and paused state. Share sound and hide-from-capture are normal settings and stay as you set them. It resumes only if the target is proven to be the same: for a window, the same window handle, owner process id, window class, program path and process start time; for a display, the same display device name and position. Otherwise it does not resume, and the notice "Your screen share stopped during the update." is shown. The host's sharing rules still apply: if the host refuses, the notice includes the host's reason.
- **Your music** resumes from the same app at the same quality, only if the same process (id, program path and start time) still runs and still plays audio. Otherwise the notice "Music stopped during the update." is shown.
- **Windows you were watching** reopen, matched by the sharer's name, if that person is still sharing.
- A short toast says "Screen share resumed" or "Music resumed".
- Restoring waits up to 60 seconds for the room to come back, then up to 10 seconds for the room to be ready. Viewers see the share freeze for a few seconds.

**The resume file.** `resume.bin` in the settings folder is encrypted with DPAPI for the current Windows user (with its own purpose string, so it is not readable as another file). It holds an expiry (2 minutes for a guest, 3 for a host), the kind, and the random token that is also on the command line of the new process. It also holds your own call state: mute and deafen, the share target and options, the music app, and the names of the sharers you watch. Every field is size-checked when read. It is read once and **deleted before it is trusted**, also when it is expired, corrupted or for another kind; a wrong token, an expired file, a file dated in the future and a file that cannot be deleted are all refused. A start without `--resume` deletes any leftover file. The invite secrets are only inside this encrypted file. Someone without your Windows account cannot read it.

## 10.7 Packages and files

| Path | Role |
|------|------|
| `internal/update` | Keys, semantic versions, manifest, signature check, limited HTTP client, check and download, PE check, self-test, swap and rollback, schedule |
| `internal/resume` | The DPAPI resume file |
| `internal/engine/update.go` | `PrepareRestart`, `CloseForUpdate`, `ResumeAfterUpdate` |
| `internal/server/resume.go` | `ExportResume`, restore on start, `Handoff` |
| `cmd/squadvoice/updater.go`, `restart.go` | Start-up, the install flow, "After I leave", the flags |
| `tools/signrelease` | Signs a release; `-keygen` makes a key |
| `internal/ui/update.go` | Banner, room notice, Updates card |

## 10.8 Tests

Manifest encoding and strictness; signature (tampered, wrong key, wrong domain, short signature); semantic version order; the redirect rules, size limits, hash mismatch and slow server with a local TLS server; swap and rollback with a failure at each step; the real program built and run with `--update-selftest`; the DPAPI resume file (round trip, expiry, deleted after load, corrupt file); host restart (guests come back without approval, "allow once" stays admitted, invites, lock, mutes and bans kept, guests wait longer than the normal limit, a guest's music and share come back); guest rejoin; the UI; the tray menu; `tools/signrelease` signing and the updater verifying the result. Own call state across a restart: muted guests and hosts send no voice after the restart; share and music resume, or are refused with a notice when the target changed (window closed, other program, reused process id, other display); watched shares come back by the sharer's name; old resume files without the self state still load.
