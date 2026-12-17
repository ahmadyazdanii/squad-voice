# 6. Development

## 6.1 Toolchain

- Language: Go, version 1.27.5 or later. The toolchain is downloaded automatically.
- Module name: `squadvoice`
- Build mode: pure Go, `CGO_ENABLED=0`. No C compiler is required.
- Target: Windows.

## 6.2 Layout

- `cmd/squadvoice`: main package
- `cmd/squadvoice-relay`: the private relay server (Linux)
- `scripts/install-relay.sh`: the relay installer (systemd or Docker)
- `Dockerfile`: the relay image
- `tools/signrelease`: signs update manifests and makes signing keys
- `.github/release-notes/`: release notes, one file per version (`vX.Y.Z.md`)
- `internal/...`: all other packages, as listed in [01-architecture.md](01-architecture.md)
- `docs/`: documentation
- `bin/`: build output (`bin/SquadVoice.exe`)

## 6.3 Build

Build script: `build.ps1`, which runs:

```
go build -trimpath -ldflags "-H windowsgui -s -w" -o bin/SquadVoice.exe ./cmd/squadvoice
```

The private relay is built for Linux (x86_64) with no cgo:

```
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=X" -o squadvoice-relay ./cmd/squadvoice-relay
```

- `-H windowsgui` builds a GUI executable with no console window.
- `-trimpath` removes local file system paths from the binary.

## 6.4 Static checks, tests, and security checks

```
go vet ./...
go test ./...
govulncheck ./...
```

CI (`.github/workflows/ci.yml`) runs these jobs:

- **test** (Windows): `gofmt`, `go mod verify`, `go mod tidy -diff`, `go vet`, `go test -count=1`, and the build (`build.ps1`).
- **Relay (Linux)**: vet and tests of the relay packages, the amd64 relay build, the Docker image build and a smoke test, `shellcheck` on `scripts/install-relay.sh`, and installer tests (install, status, update, reset-owner, uninstall) with systemd and with Docker.
- **vuln**: `govulncheck`.

- `govulncheck ./...` runs in CI and before each release.
- Every parser in `internal/proto` and `internal/invite` has a fuzz test (Go native fuzzing).
- Test scope per phase is in [04-implementation-plan.md](04-implementation-plan.md). Phase 2 requires loopback tests on `127.0.0.1`, including simulated packet loss.
- Security review items are in [07-security.md](07-security.md).

## 6.5 Dependencies

Use only the libraries listed in [01-architecture.md](01-architecture.md):

- `github.com/thesyncim/gopus` v0.2.11 (Opus)
- `github.com/flynn/noise` v1.1.0 (Noise handshake)
- `golang.org/x/crypto` (current)
- Go standard library
- Direct COM vtable calls for WASAPI (`internal/audio`); no WASAPI library
- `gioui.org` (UI)
- `github.com/huin/goupnp` (UPnP)
- `golang.org/x/sys`, `golang.org/x/text`, and `golang.org/x/exp/shiny` (see `go.mod`)
- Windows DPAPI (`CryptProtectData`) for the identity file

RNNoise v0.1.1 is not an external module. It is ported in-tree as `internal/rnnoise` (pure Go, weights embedded, no cgo), so do not add it to `go.mod`.

## 6.6 Conventions

- All code comments are written in **English**.
- Server packages (`internal/server`, and the packages it uses) must not import `internal/audio` or `internal/ui`.
- The server forwarding path makes zero allocations: reuse buffers, one reader goroutine.
- Wire formats are big endian. Every datagram is at most 1200 bytes.
- Datagrams that fail authentication are dropped silently, with no reply.
- Parsers are bounds-checked.
- Opus decoding is wrapped in `recover`.
- No secrets in logs. Never log private keys, invite secrets, or PSKs.

## 6.7 Hotkeys

- Poll key state with `GetAsyncKeyState` every 15 ms.
- Do not use a low-level keyboard hook or `RegisterHotKey`.

## 6.8 Audio threads

- Run on a locked OS thread.
- Register with MMCSS as "Pro Audio".
- Use the `eConsole` role and do not set the communications category.

## 6.9 Releasing

Versions are git tags in the form `vMAJOR.MINOR.PATCH`. A suffix marks a prerelease, for example `v1.2.0-beta.1`.

Steps:

1. Make sure `main` is green.
2. Optionally add release notes at `.github/release-notes/vX.Y.Z.md`.
3. Create an annotated tag:

   ```
   git tag -a vX.Y.Z -m "SquadVoice vX.Y.Z"
   ```

4. Push the tag:

   ```
   git push origin vX.Y.Z
   ```

GitHub Actions (`.github/workflows/release.yml`) runs five jobs on a tag:

- **build**: checks that the tag is a semantic version and that the tagged commit is on `main`; then vet, the tests, `govulncheck`, the build of `SquadVoice.exe` on Windows, the zip archive, and the Linux `amd64` build of the private relay (`squadvoice-relay-linux-amd64`). This job never sees the signing key. The installer `scripts/install-relay.sh` is copied into the release as `install-relay.sh`. Renaming the asset `squadvoice-relay-linux-amd64` breaks the installer, which downloads it by that name.
- **sign** (its own job, on a fresh runner): builds `tools/signrelease` in a step without the secret, then **signs the update manifest** (`update.json`, `update.json.sig`) in a step with the secret, for stable releases only. It writes `SHA256SUMS.txt` over all the files, `install-relay.sh` included.
- **attest**: a build provenance attestation of `SHA256SUMS.txt` (in a public repository). It covers every file listed there, the relay binary and `install-relay.sh` included.
- **publish**: creates the GitHub release as a draft, uploads the files, and publishes it, so nobody sees a release without its files. Prereleases are marked as such.
- **relay-image**: stable releases only. Builds the relay's Docker image, smoke tests it, and pushes the version tag and `latest` to the GitHub container registry.

Prereleases are not signed for the updater, which ignores them.

Every action in the workflows is pinned to a commit, and the relay image's base images are pinned by digest. Dependabot checks Go modules, GitHub Actions and the Docker image each week.

Rules:

- Release notes for each version can be written in `.github/release-notes/vX.Y.Z.md`; if the file exists, the release uses it as its notes.
- Changes reach `main` only through pull requests.
- Only admins can create `v*` tags. A tag must point to a commit on `main`.
- Published tags cannot be moved or deleted, so never reuse one. Release a new patch version instead.
- To build locally with a version number, run `.\build.ps1 -Version 1.2.3`.


### Release signing and keys

The in-app updater ([10-updates.md](10-updates.md)) accepts only releases signed with an Ed25519 key whose public half is in `internal/update/keys.go`.

**First setup (once, on a trusted machine):**

1. Make a key pair. The private seed goes to a file you name (it is never printed and an existing file is never overwritten); only the public key is printed:

   ```
   go run ./tools/signrelease -keygen update-key.seed
   ```

2. Put the printed public key (base64, 44 characters ending in `=`) into the list in `internal/update/keys.go`:

   ```go
   var trustedKeysB64 = []string{
       "BASE64-PUBLIC-KEY-HERE",
   }
   ```

3. Create the repository secret **`SQUADVOICE_UPDATE_KEY`** (Settings > Secrets and variables > Actions) with the content of the seed file: **one line, the base64 of the 32-byte seed** (44 characters), nothing else. Then delete the seed file, or keep it only in a password manager. Never commit it.
4. Release as usual. A stable tag build fails if the secret is missing, or if its seed does not match a public key embedded in `internal/update/keys.go` (so a wrong secret can never publish a release that no client would accept).

In the **sign** job the workflow builds `tools/signrelease` in its own step (without the secret) and runs it in one step that has the secret in its environment. No other job has the secret. It writes `dist/update.json` and `dist/update.json.sig` (included in `SHA256SUMS.txt` and the provenance attestation).

**Rotating the key** (so installed copies keep updating):

1. Make a new key pair (`-keygen`) and add its public key to `trustedKeysB64` **next to the old one**. Release this version, signed with the **old** key. Everyone who updates now trusts both keys.
2. Wait until most people run that version.
3. Replace the secret `SQUADVOICE_UPDATE_KEY` with the new seed. Release signed with the **new** key.
4. In a later release remove the old public key from the list.

If the signing key may have leaked: do step 1 to 3 at once, and tell people to download the new version by hand, because an attacker who has the old key can sign updates that the old list still accepts. Installed copies that only know the leaked key cannot be rescued by an update.

Checks you can run locally: `go test ./internal/update ./tools/signrelease` (signing round trip with test keys generated inside the tests).
