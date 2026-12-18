# Contributing

Thanks for helping with SquadVoice. Please also read the [Code of Conduct](CODE_OF_CONDUCT.md).

## Ways to help

- Report bugs and request features through the [issue chooser](https://github.com/ahmadyazdanii/squad-voice/issues/new/choose), using the forms.
- Report security vulnerabilities privately, as described in [SECURITY.md](SECURITY.md). Never open a public issue for them.
- Send a pull request for a fix or a feature (see below).

## Set up

You need:

- Windows (SquadVoice is Windows only).
- Go 1.27.5 or later. The toolchain is downloaded automatically.
- For relay or installer work (`cmd/squadvoice-relay`, `scripts/install-relay.sh`): Linux or WSL, and `shellcheck`. Docker is optional, for the container tests.

Build the app:

```powershell
.\build.ps1
```

The result is `bin\SquadVoice.exe`.

Before you send a change, run:

```powershell
gofmt -l .        # must print nothing
go vet ./...
go test -count=1 ./...
```

## Workflow

1. Fork the repository.
2. Create a branch from `main`.
3. Make one small, focused change per pull request.
4. Open a pull request against `main`.
5. Fill in the pull request template.

## Pull request rules

- Nobody pushes to `main` directly, including maintainers. All changes go through a pull request.
- The pull request title must be a [Conventional Commit](#commit-messages). Pull requests are squash-merged, so the title becomes the commit message and the changelog line.
- These status checks must pass: `test` and `pr-title`.
- CI also runs the **Relay (Linux)** and **vuln** jobs. Relay changes should pass them too: the relay tests, `shellcheck` on `scripts/install-relay.sh`, and the installer tests.
- The branch must be up to date with `main`, and all conversations must be resolved.
- At least one approval from a code owner (see `.github/CODEOWNERS`) is required. Only approvals from people with write access count.
- New commits dismiss earlier approvals.
- Maintainers merge pull requests.
- When no other code owner exists, the repository admin may merge their own pull request without another approval. The pull request and the passing checks are still required.

## Commit messages

Commits follow [Conventional Commits](https://www.conventionalcommits.org/): `type(scope): short description`. The scope is optional. Release notes are generated from these messages, so each commit shows up in the changelog with its author.

| Type | Use it for | Changelog section |
|------|------------|-------------------|
| `feat:` | a new feature | Features |
| `fix:` | a bug fix | Bug fixes |
| `perf:` | a speed or memory improvement | Performance |
| `security:` | a security fix or hardening | Security |
| `docs:` | documentation only | Documentation |
| `ci:` | workflows and automation | left out |
| `chore:` | maintenance, tooling | left out |
| `style:`, `test:` | formatting, tests only | left out |
| `refactor:`, `build:` | code or build changes without a visible effect | Other |

Add `!` after the type (or a `BREAKING CHANGE:` footer) for a breaking change. It is listed first under Breaking changes.

Examples:

```
feat(ui): show the version in settings
fix(engine): keep a dismissed end message dismissed
perf(audio): avoid an allocation in the mixer
security(proto): reject replayed handshakes
docs: explain port forwarding
feat(config)!: rename the port setting
ci: pin actions to commit SHAs
fix(relay): reject a claim code that was already used
```

Keep the first line short, in the imperative ("add", not "added"), and write messages in English. Do not paste links or @mentions into them.

## License

SquadVoice is licensed under the PolyForm Noncommercial License 1.0.0 (see `LICENSE.md`). By contributing, you agree that your contributions are provided under the same license.

