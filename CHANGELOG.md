# Changelog

All notable changes to the Dopbase Go SDK are documented in this file.

## 0.1.0 - 2026-12-19

First release, as the Go module `github.com/dophq/go-sdk`. It loads an
environment's secrets from a [Dopbase](https://dopbase.com) server at
runtime and picks up changes without a restart. It behaves like the
[Node SDK](https://github.com/dophq/node-sdk) 0.1.2: same environment
variables, endpoint, checks and error codes.

### Added

- `dopbase.New` and `Client.Load` load secrets from
  `GET /api/v1/runtime/secrets` with `DOPBASE_SERVER` and `DOPBASE_TOKEN`. Set
  `DOPBASE_ENV` to check that the token belongs to the environment you expect.
- Refresh modes `RefreshOnce`, `RefreshPoll` and `RefreshTTL`. The default,
  `RefreshAuto`, polls on servers and uses a TTL on serverless platforms. An
  unchanged environment costs a 304. See
  [Refresh](README.md#refresh-and-secret-rotation).
- `Get`, `Lookup`, `Has`, `Require` and `All`, with `Validate` to check the
  values and `Defaults` for missing keys.
- `OnChange`, `OnError`, `Snapshot` and `Refresh`.
- An encrypted copy of the last good values (a file, memory or your own
  `Store`) for cold starts, network errors and 5xx responses, in the Node
  SDK's format. See
  [Offline fallback](README.md#error-handling-and-offline-fallback).
- `LoadEnv` and `Client.Inject` fill the process environment as a godotenv
  replacement, block names such as `LD_PRELOAD`, and remove `DOPBASE_TOKEN`
  afterwards.
- Errors are `*dopbase.Error` with a stable `Code`, matched by kind with
  `errors.Is` (`ErrAuth`, `ErrNetwork`, `ErrValidation` and others).
- `dopbasetest` serves values from memory for app tests without a server.
