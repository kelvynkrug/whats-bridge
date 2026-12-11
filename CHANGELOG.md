# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Initial project structure, architecture docs and ADRs.
- Daemon built on whatsmeow: pairing, reconnection, live, offline and history ingestion
  into SQLite with full text search, and retention.
- Local HTTP API, SSE events and the embedded dashboard.
- Two step send gate: draft and confirm, blocklist, rate limits, quiet hours, human
  pacing and the WhatsApp new conversation quota.
- Media: transcription with whisper.cpp, video keyframes, and outgoing image, video,
  audio and document messages.
- MCP server with the 16 `wa_*` tools.
- CLI with setup, lifecycle, doctor, launchd and systemd services, and an importer for
  data from an earlier Node.js bridge built on Baileys.
- Docker image and compose file.

### Fixed

- systemd user unit: `WorkingDirectory` is no longer quoted, which systemd rejects as a
  non-absolute path, so `service install` now actually starts the daemon on Linux (#19).

[Unreleased]: https://github.com/kelvynkrug/whats-bridge/commits/main
