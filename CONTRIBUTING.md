# Contributing to whats-bridge

Thanks for your interest in whats-bridge. Contributions of every size are welcome, from
fixing a typo to designing a new feature. This guide explains how to get set up and what
we expect from a change so it can be reviewed and merged quickly.

## Ways to help

- **Pick up an issue.** Issues labeled
  [`good first issue`](https://github.com/kelvynkrug/whats-bridge/labels/good%20first%20issue)
  are small and well scoped. Issues labeled
  [`help wanted`](https://github.com/kelvynkrug/whats-bridge/labels/help%20wanted) are
  ones where outside help is especially appreciated. Leave a comment before you start so
  nobody duplicates the work.
- **Follow the roadmap.** Planned work is grouped in
  [milestones](https://github.com/kelvynkrug/whats-bridge/milestones). It is a good place
  to see what is coming next and where a hand would make a difference.
- **Improve the docs.** Clearer explanations, better examples and fixes to outdated
  instructions are always valuable.
- **Test on real accounts.** Reports from people running whats-bridge with a secondary
  WhatsApp account on different operating systems help us find problems that unit tests
  cannot. Please read the safety notes below first.
- **Report bugs and suggest features** through the issue templates.

## Development setup

You will need:

- [Go](https://go.dev/dl/) 1.26 or newer
- [ffmpeg](https://ffmpeg.org/), used for media conversion
- [whisper-cli](https://github.com/ggml-org/whisper.cpp) (optional), only needed to run the
  audio transcription tests
- [golangci-lint](https://golangci-lint.run/) v2.16.0, the version CI pins, for `make lint`

Clone the repository and run the usual targets:

```bash
git clone https://github.com/kelvynkrug/whats-bridge.git
cd whats-bridge
make test    # go test -race ./...
make lint    # golangci-lint run
make build   # builds bin/whats-bridge
```

The `Makefile` is short, so take a look at it for the other targets (`fmt`, `tidy`, `run`,
`clean`).

## Safety first: accounts and state

whats-bridge talks to a real WhatsApp account. Mistakes here can get a number restricted or
banned, so please follow these rules:

- **Never test with your main WhatsApp account.** Use a secondary number that you can afford
  to lose.
- **Never run two daemons with the same state directory.** Two sessions sharing the same
  credentials will conflict, and WhatsApp may unlink the device or flag the account. If you
  run a development build next to an installed one, point it to a separate state directory.
- Never commit session files, databases, tokens, `.env` files or media downloaded from a
  real account.

## Project conventions

- **Read [`docs/architecture.md`](docs/architecture.md) before changing behavior.** It
  describes the components, the local HTTP API, the MCP tools and the send gate. If your
  change alters behavior, update that document in the same pull request.
- **Record significant decisions as an ADR.** Add a new file in [`docs/adr/`](docs/adr/)
  following the existing numbering whenever you introduce a new dependency, change a
  public interface, or make a trade off that future contributors should understand.
- **English everywhere.** Code, identifiers, comments and log messages are written in
  English.
- **Conventional Commits**, in English, short and in the imperative mood:
  `feat: add media download endpoint`, `fix: handle reconnect after logout`,
  `docs: clarify send gate flow`, `chore: bump whatsmeow`.
- **Branch names** use the same type as a prefix: `feat/...`, `fix/...`, `docs/...`,
  `chore/...`.
- **Small, focused pull requests.** One concern per pull request is much easier to review
  than a large mixed change. If a change grows, split it.
- **Tests are required.** New behavior needs tests, and bug fixes should come with a test
  that fails without the fix. `go test -race ./...` must pass.
- **Logging hygiene.** Never log message bodies at info level or above, and never log
  secrets such as session keys, API tokens or pairing codes. Phone numbers and message
  content belong at debug level at most.

## Submitting a pull request

1. Fork the repository and create a branch from `main`.
2. Make your change, with tests and documentation.
3. Run `make fmt`, `make lint` and `make test` locally.
4. Open a pull request and fill in the template. Link the related issue if there is one.

A maintainer will review it as soon as possible. Feedback is meant to improve the change,
not to judge the person, so feel free to ask questions or push back.

## Security issues

Please do **not** open a public issue for security problems. Follow the process in
[SECURITY.md](SECURITY.md) to report them privately.

## Code of conduct

This project follows the [Contributor Covenant](CODE_OF_CONDUCT.md). By taking part, you
agree to uphold it.
