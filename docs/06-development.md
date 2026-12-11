# 6. Development

## 6.1 Toolchain

- Language: Go, version 1.27.5 or later. The toolchain is downloaded automatically.
- Module name: `squadvoice`
- Build mode: pure Go, `CGO_ENABLED=0`. No C compiler is required.
- Target: Windows.

## 6.2 Layout

- `cmd/squadvoice`: main package
- `internal/...`: all other packages, as listed in [01-architecture.md](01-architecture.md)
- `docs/`: documentation
- `bin/`: build output (`bin/SquadVoice.exe`)

## 6.3 Build

Build script: `build.ps1`, which runs:

```
go build -trimpath -ldflags "-H windowsgui -s -w" -o bin/SquadVoice.exe ./cmd/squadvoice
```

- `-H windowsgui` builds a GUI executable with no console window.
- `-trimpath` removes local file system paths from the binary.

## 6.4 Static checks, tests, and security checks

```
go vet ./...
go test ./...
govulncheck ./...
```

- `govulncheck ./...` runs before each release.
- Every parser in `internal/proto` and `internal/invite` has a fuzz test (Go native fuzzing).
- Test scope per phase is in [04-implementation-plan.md](04-implementation-plan.md). Phase 2 requires loopback tests on `127.0.0.1`, including simulated packet loss.
- Security review items are in [07-security.md](07-security.md).

## 6.5 Dependencies

Use only the libraries listed in [01-architecture.md](01-architecture.md):

- `github.com/thesyncim/gopus` v0.2.11 (Opus)
- `github.com/flynn/noise` v1.1.0 (Noise handshake)
- `golang.org/x/crypto` (current)
- Go standard library
- `github.com/moutend/go-wca` (WASAPI), or direct COM vtable calls where the library falls short
- `gioui.org` (UI)
- `github.com/huin/goupnp` (UPnP)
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

GitHub Actions (`.github/workflows/release.yml`) then runs the tests and security scans, builds on Windows, and publishes `SquadVoice.exe`, the zip archive, and `SHA256SUMS.txt` to GitHub Releases.

Rules:

- Changes reach `main` only through pull requests.
- Only admins can create `v*` tags. A tag must point to a commit on `main`.
- Published tags cannot be moved or deleted, so never reuse one. Release a new patch version instead.
- To build locally with a version number, run `.\build.ps1 -Version 1.2.3`.
