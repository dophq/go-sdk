# Dopbase SDK for Go

[![Go Reference](https://pkg.go.dev/badge/github.com/dophq/go-sdk.svg)](https://pkg.go.dev/github.com/dophq/go-sdk)
[![CI](https://github.com/dophq/go-sdk/actions/workflows/ci.yml/badge.svg)](https://github.com/dophq/go-sdk/actions/workflows/ci.yml)
[![License](https://img.shields.io/github/license/dophq/go-sdk)](https://github.com/dophq/go-sdk/blob/main/LICENSE)

Load secrets and environment variables at runtime in Go servers, containers
and serverless functions. Standard library only, no third-party dependencies.

The official Go SDK for [Dopbase](https://dopbase.com), the
[open-source](https://github.com/dophq/dopbase), self-hosted secrets manager
that ships as a single binary. It loads the secrets of a Dopbase
[environment](https://docs.dopbase.com/guide/projects-environments-secrets) into your program at
runtime with a [runner token](https://docs.dopbase.com/reference/glossary#runner-token), so no
`.env` file travels with your code.

The SDK keeps the values in memory and checks for changes with a conditional
request. It also keeps an encrypted copy, so a cold start or a Dopbase outage
doesn't take the program down. It behaves like the
[Node SDK](https://github.com/dophq/node-sdk): same environment variables,
same endpoint, same checks, same error codes. See
[how Dopbase works](https://dopbase.com/how-it-works) for the server side.

## Install

```bash
go get github.com/dophq/go-sdk
```

The package name is `dopbase`. Go 1.25 or later.

## Quick start

You need a Dopbase server, either your own
([quick start](https://docs.dopbase.com/guide/quick-start)) or
[Dopbase Cloud](https://docs.dopbase.com/cloud/). Create a
[runner token](https://docs.dopbase.com/reference/glossary#runner-token) for the environment in
the [Admin UI](https://docs.dopbase.com/ui/projects-environments) or with
[`dopbase token create`](https://docs.dopbase.com/cli/commands), then set two environment
variables:

```bash
DOPBASE_SERVER=acme.dopbase.dev
DOPBASE_TOKEN=dbs_...
```

```go
import dopbase "github.com/dophq/go-sdk"

client, err := dopbase.New(dopbase.Options{})
if err != nil {
	log.Fatal(err)
}
defer client.Close()

if err := client.Load(ctx); err != nil {
	log.Fatal(err)
}

dsn := client.Get("DATABASE_URL")
```

The token decides which environment you get, so the SDK needs nothing else.
Create one client at startup and share it; it's safe for concurrent use.
`Load` does the network work, and calling it again is cheap.

### Check the values

Pass `Validate` to check the values before the client uses them. Return a
`dopbase.Issues` to report each key on its own line:

```go
client, err := dopbase.New(dopbase.Options{
	Validate: func(values map[string]string) error {
		var issues dopbase.Issues
		if _, err := strconv.Atoi(values["PORT"]); err != nil {
			issues = append(issues, dopbase.Issue{Key: "PORT", Message: "must be a number"})
		}
		if len(issues) > 0 {
			return issues
		}
		return nil
	},
})
```

If the values don't pass, the first `Load` returns an error that matches
`dopbase.ErrValidation` and lists the keys. Keep secret values out of your
messages, since they end up in that error.

### React to secret changes without a restart

```go
stop := client.OnChange(func(values map[string]string, changes dopbase.ChangeSet) {
	pool.Reconnect(values["DATABASE_URL"])
}, "DATABASE_URL")
defer stop()
```

Leave out the keys to hear about every change. The `ChangeSet` holds key
names only (`Added`, `Changed`, `Removed`), never values. Listeners run on the
goroutine that refreshed. One can call `Refresh` or `Close`, and a panic in a
listener is logged instead of crashing the program.

### Load secrets into the environment

For code that reads `os.Getenv`, load and inject once at the top of `main`:

```go
func main() {
	if err := dopbase.LoadEnv(context.Background()); err != nil {
		log.Fatal(err)
	}
	// os.Getenv("DATABASE_URL") now works.
}
```

With a client you already have, call `client.Inject(dopbase.InjectOptions{})`
after `Load`.

Injection leaves variables that are already set alone unless you pass
`Override`. It never sets `PATH`, `HOME`, `PS1`, `PS2`, or names starting with
`DOPBASE_`, `XDG_` or `LC_`. Names that make a program load extra code
(`LD_PRELOAD`, `DYLD_INSERT_LIBRARIES`, `NODE_OPTIONS` and a few others) are
skipped with a warning unless you list them in `Allow`. These are the same
[reserved names](https://docs.dopbase.com/guide/run-an-application#reserved-names) and
[code-loading names](https://docs.dopbase.com/guide/run-an-application#names-that-load-code) that
`dopbase run` skips. Afterwards
`DOPBASE_TOKEN` is removed from the environment, so child processes can't
read it. Another client in the same process still finds it.

| `InjectOptions`   | Effect                                         |
| ----------------- | ---------------------------------------------- |
| `Override`        | Replace variables that are already set         |
| `Only`, `Exclude` | Inject only these keys, or never these         |
| `Prefix`          | Inject only keys that start with this          |
| `Allow`           | Code-loading names to inject anyway            |
| `KeepToken`       | Leave `DOPBASE_TOKEN` in the environment       |
| `Sync`            | Write later changes into the environment too   |

The environment belongs to the whole process, so inject at startup, before
other goroutines read it. With `Sync`, later writes come from the refresh
goroutine; under cgo, C code reading the environment at the same moment can
race with them.

### Migrate from godotenv

godotenv reads a `.env` file from disk. This SDK reads the same values from
your Dopbase server, so they stay out of the repo and the image. For why that
matters, see [dotenv explained](https://dopbase.com/blog/dotenv-explained) and
[committed a secret? Removing the file is not enough](https://dopbase.com/blog/committed-a-secret-removing-the-file-is-not-enough).

| godotenv                              | dopbase                                  |
| ------------------------------------- | ---------------------------------------- |
| `godotenv.Load()`                     | `dopbase.LoadEnv(ctx)`                   |
| `import _ "github.com/joho/godotenv/autoload"` | `dopbase.LoadEnv(ctx)` at the top of `main` |
| A `.env` file next to the program     | `DOPBASE_SERVER` and `DOPBASE_TOKEN`     |

There is no autoload package on purpose: it would make a network call in
`init()`, with no context, in every program and test that imports it. If you
already have a `.env` file, [import it into Dopbase](https://docs.dopbase.com/guide/import-env)
first.

## Configuration

| Env var             | Option   | Meaning                                                                                                                                             |
| ------------------- | -------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| `DOPBASE_SERVER`    | `Server` | The server, such as `acme.dopbase.dev`                                                                                                              |
| `DOPBASE_TOKEN`     | `Token`  | A runner token: `dbs_` followed by 43 characters                                                                                                    |
| `DOPBASE_ENV`       | `Env`    | Optional. The environment you expect (`env_…` or `project/env`). If the token belongs to another one, the server refuses before reading any value. See [environment targeting](https://docs.dopbase.com/cli/environment-targeting) |
| `DOPBASE_CACHE_DIR` |          | Where the encrypted copy is kept                                                                                                                    |
| `DEBUG=dopbase`     |          | Debug messages on stderr when you pass no `Logger`                                                                                                  |

`DOPBASE_SERVER` takes a bare host (`acme.dopbase.dev` means
`https://acme.dopbase.dev`) or a URL with a base path such as
`https://example.com/dopbase`. Plain `http://` is allowed only for
`localhost`, `127.0.0.1` and `[::1]`. Write an international domain in its
`xn--` form. The Dopbase CLI reads the
[same variable](https://docs.dopbase.com/cli/environment-variables). The SDK ignores
`DOPBASE_HOST`, which a Dopbase server uses for the address it listens on, and
`DOPBASE_URL`, the CLI's name for it before Dopbase 0.2.4.

Options set in code win over environment variables. A zero value means the
default.

| Option           | Default                          | Notes                                                                        |
| ---------------- | -------------------------------- | ---------------------------------------------------------------------------- |
| `Refresh`        | `RefreshAuto`                    | `RefreshOnce`, `RefreshPoll` or `RefreshTTL`. See below                      |
| `Interval`       | 5 minutes                        | How often `RefreshPoll` checks. At least 15 seconds                          |
| `TTL`            | 60 seconds                       | How long `RefreshTTL` trusts values before checking again                    |
| `Timeout`        | 5 seconds                        | Per request                                                                  |
| `Retries`        | 2                                | After a network error, 5xx, 408 or 429. At most 5. `NoRetries` turns them off |
| `Validate`       |                                  | Checks the values. See above                                                 |
| `Defaults`       |                                  | Values for keys the server doesn't return                                    |
| `Fallback`       | A `FileStore`                    | `NoFallback` turns the stored copy off. You can pass your own `Store`        |
| `FallbackMaxAge` | 7 days                           | How old the stored copy may be when the server is down                       |
| `HTTPClient`     | A new `http.Client`              | The SDK uses a copy that refuses redirects. Yours isn't changed              |
| `Logger`         | `slog.Default()` for warnings    | A `*slog.Logger`. Debug messages go to it at debug level                     |

## Refresh and secret rotation

Every check sends the last ETag as `If-None-Match`. While nothing has changed,
Dopbase answers `304 Not Modified` without decrypting anything or writing an
audit event, so frequent checks are cheap. Each real change costs one full
response.

| `Refresh`     | What happens                                                        | Picked by `RefreshAuto` on        |
| ------------- | ------------------------------------------------------------------- | --------------------------------- |
| `RefreshOnce` | One fetch at the first `Load`                                       |                                   |
| `RefreshPoll` | A check every `Interval` in a background goroutine, with jitter     | Servers and containers            |
| `RefreshTTL`  | Values are trusted for `TTL`, then the next `Load` checks first     | Serverless functions              |

`RefreshAuto` picks `RefreshTTL` when it sees `AWS_LAMBDA_FUNCTION_NAME`,
`K_SERVICE` (Cloud Run), `FUNCTION_TARGET` (Cloud Functions),
`FUNCTIONS_WORKER_RUNTIME` (Azure Functions), `VERCEL` or `NETLIFY`, since
those platforms freeze or throttle the process between requests.

In `RefreshTTL`, `Load` returns at once while the values are younger than
`TTL`. After that it waits for the check, which is usually a 304. A failed
check keeps the old values, goes to `OnError`, and `Load` doesn't check again
for one `TTL`. While the server is down, polling backs off up to 30 minutes.

`Refresh(ctx)` checks right away, whatever the mode. It returns an error if the
check fails, and also while the server's current values fail `Validate`.

## Error handling and offline fallback

| Situation                                                            | What the SDK does                                                                                                                                                       |
| -------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Network error, timeout, 5xx, 408 or 429                              | Retries with backoff. If it still fails, keeps serving the values it has. On a cold start it uses the encrypted copy if it's younger than `FallbackMaxAge`, and the snapshot's `Stale` field is true |
| Token missing, revoked or expired (401), or not a runner token (403) | Never falls back. The first `Load` returns `ErrAuth`. A running client keeps its values, reports the error and stops checking                                          |
| `Env` names another environment                                      | `ErrScope`                                                                                                                                                              |
| Server too old to have `/api/v1/runtime/secrets`                     | `ErrUnsupportedServer`                                                                                                                                                  |
| New values fail `Validate`                                           | The first `Load` fails. Later, the old values stay, the error is reported once, `Stale` is true, and `Refresh` fails until the server has values that pass             |
| Your `ctx` ends, or you call `Close`                                 | Code `ABORTED`. Never falls back                                                                                                                                         |
| No network and no stored copy                                        | `Load` fails, so the program stops at startup instead of running without secrets                                                                                       |

Background failures go to `OnError` listeners, or to the logger as warnings if
there are none. They never crash the program. For server-side causes, such as
a revoked token or an unreachable server, see
[troubleshooting](https://docs.dopbase.com/reference/troubleshooting).

Every error is a `*dopbase.Error` with a stable `Code`, plus `Status` and the
server's `RequestID` when it came from a response. Match the kind with
`errors.Is`:

```go
if err := client.Load(ctx); err != nil {
	var e *dopbase.Error
	if errors.As(err, &e) {
		log.Println(e.Code, e.RequestID)
	}
	if errors.Is(err, dopbase.ErrAuth) {
		// rotate the token
	}
}
```

The kinds are `ErrConfig`, `ErrAuth`, `ErrScope`, `ErrNetwork`, `ErrServer`,
`ErrValidation`, `ErrUnsupportedServer`, `ErrNotLoaded`, `ErrClosed` and
`ErrKeyMissing`. A network error's `Code` says why the request failed. Match
on the `Code` rather than on the cause, since operating systems report the
same failure with different error numbers. `errors.Is` still reaches the
cause, such as `context.Canceled`.

| `Code`               | Meaning                                                                     |
| -------------------- | --------------------------------------------------------------------------- |
| `TLS_ERROR`          | The server's certificate isn't trusted, has expired, or is for another host |
| `CONNECTION_REFUSED` | Nothing is listening at `DOPBASE_SERVER`                                    |
| `DNS_ERROR`          | The host name doesn't resolve                                               |
| `CONNECTION_RESET`   | The connection closed before the server answered                            |
| `TIMEOUT`            | No answer within `Timeout`                                                  |
| `ABORTED`            | Your `ctx` ended, or the client was closed                                  |
| `NETWORK_ERROR`      | Anything else. The message includes the reason                              |

All of them except `ABORTED` are retried and can fall back to the stored copy.

For a local server with a self-signed certificate, use
`http://localhost:<port>` (plain HTTP is allowed for localhost), or add the
certificate to the system's trusted certificates.

```go
snapshot, ok := client.Snapshot()
// Project, ProjectID, Environment, EnvironmentID, Revision, FetchedAt, Source ("live" or "store"), Stale
```

## Where the copy is kept

| Platform                                         | Default refresh | Copy kept between starts                                    |
| ------------------------------------------------ | --------------- | ----------------------------------------------------------- |
| Servers, containers, VMs                         | Poll            | An encrypted file in the user's cache folder, `dopbase/`    |
| AWS Lambda, Cloud Run, Cloud Functions, Azure Functions, Vercel, Netlify | TTL | An encrypted file in a per-user folder in the temp dir |

Set `DOPBASE_CACHE_DIR` to pick the folder, pass `dopbase.NewMemoryStore()` to
keep the copy in memory, or implement `Store` to keep it somewhere else. A
`Store` only ever sees encrypted bytes. The copy uses the Node SDK's format,
so one SDK can read a copy the other wrote when both use the same folder.

## Security

- Error messages and logs never show a secret value or the token. `%v`, `%+v`,
  `%#v`, JSON and `slog` output of a `Client` or `Options` show the token as
  `dbs_***`.
- The stored copy is encrypted with AES-256-GCM. The key is derived from the
  token and the server with HKDF, so another token can't read it. Files are
  readable by their owner only (mode 0600), in a folder the SDK checks nobody
  else can write to.
- Redirects are refused, and HTTPS is required except on localhost.
- Responses are checked the way
  [`dopbase run`](https://docs.dopbase.com/guide/run-an-application) checks
  them: at most 1000 entries and 4 MiB, no empty or duplicate keys, no `=` or
  NUL in keys, no `null` where a string belongs.

The server side is described in the
[Dopbase security model](https://docs.dopbase.com/reference/security).

## Testing your app

`github.com/dophq/go-sdk/dopbasetest` serves values from memory through the
real response handling, `Validate` and change events, with no network:

```go
client := dopbasetest.New(map[string]string{"FLAG": "off"})
defer client.Close()
_ = client.Load(ctx)

_ = client.Set(ctx, map[string]string{"FLAG": "on"}) // OnChange listeners run before Set returns
```

`dopbasetest.Client` embeds `*dopbase.Client`, so pass `client.Client` to code
that takes the real type.

## API reference

The full reference is on [pkg.go.dev](https://pkg.go.dev/github.com/dophq/go-sdk).

- `Get(key)` returns the value, or `""` when the key isn't set or nothing is
  loaded. `Lookup(key)` also says whether it's set, like `os.LookupEnv`.
- `Require(key)` returns an error matching `ErrNotLoaded` or `ErrKeyMissing`.
- `Has(key)` tells you whether a key is set.
- `All()` returns a copy of every value.
- `Close()` stops background checks and cancels a request in progress. Values
  stay readable.

## How it differs from the Node SDK

- `Validate` takes the place of a Standard Schema. It checks values but
  doesn't convert them.
- Durations are `time.Duration` values, not strings such as `'5m'`.
- There's no `waitUntil` or `maxStale`. In `RefreshTTL`, `Load` always waits
  for the check once `TTL` has passed, which is what the Node SDK does on a
  platform without `waitUntil`.
- `LoadEnv` takes the place of `--import @dopbase/sdk/register`.
- A cancelled request never falls back to the stored copy.
- Release tags start with `v` (`v0.1.0`), as Go modules require.

## Versioning

Releases follow [semantic versioning](https://semver.org). Before 1.0, a minor
release such as 0.2.0 may change the API, and a patch release such as 0.1.1
won't. Read the [changelog](CHANGELOG.md) before you upgrade. The encrypted
copy's format follows the Node SDK, so the two SDKs keep reading each other's
copies across releases.

## Requirements

A Dopbase server with the
[runtime gate](https://docs.dopbase.com/reference/api#runtime-secrets-for-runner-tokens)
(`GET /api/v1/runtime/secrets`) and a runner token. See
[product status](https://docs.dopbase.com/guide/product-status) for what the
current server release includes. To set one up, follow the
[quick start](https://docs.dopbase.com/guide/quick-start) or the
[self-hosted](https://docs.dopbase.com/self-hosting/) guide. Go 1.25 or later.

## Learn more

- [Dopbase](https://dopbase.com), the self-hosted secrets manager this SDK reads from, and
  [how it works](https://dopbase.com/how-it-works)
- [Dopbase server on GitHub](https://github.com/dophq/dopbase)
- [Dopbase documentation](https://docs.dopbase.com/), the [quick start](https://docs.dopbase.com/guide/quick-start) and the
  [REST API reference](https://docs.dopbase.com/reference/api)
- [Projects, environments and secrets](https://docs.dopbase.com/guide/projects-environments-secrets)
- [Giving AI agents access to secrets](https://dopbase.com/ai-agents)
- The [Dopbase blog](https://dopbase.com/blog), for example
  [the best open-source self-hosted secrets managers](https://dopbase.com/blog/best-open-source-self-hosted-secrets-manager),
  [sharing env variables with a team](https://dopbase.com/blog/share-env-variables-with-team) and
  [why development shouldn't have production secrets](https://dopbase.com/blog/development-should-not-have-production-secrets)
- [Changelog](https://github.com/dophq/go-sdk/blob/main/CHANGELOG.md)
- [Contributing](CONTRIBUTING.md) and the [security policy](SECURITY.md)
- [Issues and feature requests](https://github.com/dophq/go-sdk/issues)

## License

Apache-2.0
