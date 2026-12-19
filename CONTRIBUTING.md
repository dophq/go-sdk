# Contributing

Thanks for helping with the Dopbase Go SDK. Bug reports, fixes and doc
improvements are all welcome. For anything security related, follow
[SECURITY.md](SECURITY.md) instead of opening an issue.

## Set up

You need Go 1.25 or later. The SDK uses only the standard library, so there
is nothing to install.

```bash
git clone https://github.com/dophq/go-sdk.git
cd go-sdk
go test ./...
```

## Before you open a pull request

Run what CI runs:

```bash
gofmt -l .
go vet ./...
go test -race -count=1 ./...
go run honnef.co/go/tools/cmd/staticcheck@latest ./...
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

`gofmt -l .` should print nothing. CI also tests on Go 1.25, Windows and
macOS.

Tests use a fake `http.RoundTripper` (see `helpers_test.go`) and
`testing/synctest` for anything involving time, so they never call a real
server or sleep. A new test should fail when the code it covers is broken:
break the code, watch the test fail, then put the code back.

## Where things are

Everything public lives in the root package `dopbase`:

| File            | What's in it                                             |
| --------------- | -------------------------------------------------------- |
| `client.go`     | `Client`, `New`, `Load`, `Refresh`, the getters, `LoadEnv` |
| `refresh.go`    | first load, polling, TTL checks, the stored copy         |
| `listeners.go`  | `OnChange`, `OnError`, `ChangeSet`                       |
| `options.go`    | `Options` and refresh modes                              |
| `config.go`     | reading env vars, checking the server URL and token      |
| `transport.go`  | HTTP requests, retries, error codes                      |
| `response.go`   | parsing and checking the server's response               |
| `sealed.go`     | the encrypted copy: key derivation, AES-GCM, record format |
| `store.go`      | `Store`, `MemoryStore`, `FileStore`                      |
| `inject.go`     | `Inject` and the names it refuses to set                 |
| `errors.go`     | `Error`, error kinds and codes                           |
| `redact.go`     | how a client or options print without the token          |
| `version.go`    | `Version`                                                |

`dopbasetest/` is the in-memory client for users' tests.

## Keep in step with the Node SDK

This SDK behaves like the [Node SDK](https://github.com/dophq/node-sdk): same
environment variables, endpoint, checks, error codes and messages. A change
to behavior here should match a change there, or the README's "How it
differs from the Node SDK" section should say why it doesn't.

The encrypted copy is byte compatible with the Node SDK, so both can share a
cache folder. `testdata/node-stored-copy.json` was written by the Node SDK,
and `TestReadsACopyTheNodeSDKWrote` must keep passing. Don't change the key
derivation, the record format or the file names without changing both SDKs.

## Changelog

Add a line for every change users would notice under `## Unreleased` in
[CHANGELOG.md](CHANGELOG.md), grouped as Added, Changed or Fixed.

## Releasing

Maintainers only:

1. Set `Version` in `version.go` to the new version, such as `0.2.0`.
2. Rename `## Unreleased` in `CHANGELOG.md` to `## 0.2.0 - YYYY-MM-DD`.
3. Merge to `main` and wait for CI to pass on every platform. Windows and
   Go 1.25 only run there.
4. Tag that commit and push the tag:

   ```bash
   git tag v0.2.0
   git push origin v0.2.0
   ```

The release workflow checks that the tag, `Version` and the changelog agree,
runs CI, warms the Go module proxy and opens a GitHub release with the
changelog section. Never move or delete a pushed tag: the Go module proxy
keeps the first version it saw. Fix a bad release with a new version and a
`retract` line in `go.mod`.
