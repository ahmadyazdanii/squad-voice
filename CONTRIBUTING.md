# Contributing

Thanks for helping with SquadVoice. Before you send a change:

```powershell
gofmt -l .        # must print nothing
go vet ./...
go test -count=1 ./...
```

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
```

Keep the first line short, in the imperative ("add", not "added"), and write messages in English. Do not paste links or @mentions into them.

## License

SquadVoice is licensed under the PolyForm Noncommercial License 1.0.0 (see `LICENSE.md`). By contributing, you agree that your contributions are provided under the same license.
