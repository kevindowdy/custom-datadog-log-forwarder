# Changelog

## [Unreleased]

### Added
- Structured fields written by golang-applog, python-applog and dart-applog
  (`run_id`, `logger`, `module`, `function`, `line`, `pid`, nested `extra`) are
  now forwarded to Datadog as custom attributes; an `exception` object is
  translated to Datadog's standard `error.kind` / `error.message` /
  `error.stack`. Datadog-reserved keys in a source line are never forwarded.
- `LOG_ROLLOVER_GRACE_MINUTES` (default 60): for a while after local midnight
  the previous day's log file is scanned too, so lines written after the last
  pre-midnight run are no longer stranded. A failure on one day no longer
  blocks the other.

### Fixed
- Unit-test fixtures and expectations that still used the pre-0.2.1 field
  names (`application`) or expected `DD_LOG_SOURCE`/`DD_LOG_SERVICE` overrides
  that were intentionally disabled, so `go test ./...` passes again.

## [0.3.0] - 2026-11-10

### Added
- New log struct for UiPath logs that required custom parsing.

## [0.2.1] - 2026-11-04

### Changed
- Attribute source logs used in LogEntry (application -> app and source_timestamp -> timestamp)

### Added 
- Build instructions for Windows environment

## [0.2.0] - 2026-09-18

### Added
- Implemented the forwarder: `internal/forwarder` parses the source log
  file (JSON lines with a `log_id` field), skips lines already recorded as
  sent in a per-day dedup tracking file, batches the rest by item
  count/byte size, and sends them to Datadog via `utilities/datadogclient`.
- Added `DD_API_BASE_URL` to override the Logs Submit endpoint, for
  routing through an internal proxy or for testing.
- Added an end-to-end integration test (`tests/integration_test.go`) that
  builds and runs the real binary twice against a local fake Datadog
  server, proving dedup holds across separate runs.

### Changed

- Renamed the module from the inherited `golang-template` placeholder to
  `github.com/kevindowdy/custom-datadog-log-forwarder`.

## [0.1.0] - 2026-09-18

### Added

- Initial project template for forwarder
