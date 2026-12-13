# oops

Single-binary crash reporting and error tracking server.

One static Go binary, one SQLite database, zero external dependencies. Includes a web dashboard, CLI, source map symbolication, and privacy-first SDKs for Dart/Flutter and JavaScript.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/dashboard-dark.png">
  <img alt="oops dashboard showing grouped errors, crashes, and hangs across web, mobile, desktop, and backend" src="docs/dashboard.png">
</picture>

## vs. self-hosted Sentry

| | [Self-hosted Sentry](https://develop.sentry.dev/self-hosted/) (minimum) | **oops** |
| --- | --- | --- |
| **CPU** | 4 cores | 1 shared vCPU (`0%` idle) |
| **RAM** | 16 GB (+ 16 GB swap) | ~16–50 MB RSS (256 MB for large source maps) |
| **Disk** | 20 GB | 12 MB binary + one SQLite file |
| **Stack** | Docker Compose (ClickHouse, Kafka, Postgres, Redis, …) | 1 static binary |

## Features

- **Single binary, single SQLite file** — static `CGO_ENABLED=0` binary with embedded dashboard, HTTP API, CLI, and nightly backups (`SIGUSR1`).
- **Grouped issues, not log streams** — groups `error`, `crash`, and `hang` reports by fault across builds and platforms (line-number independent).
- **Readable stacks** — symbolicates JavaScript, WebAssembly, and `dart2js` minified names from uploaded source maps and links frames to source commits.
- **Version-aware fixes** — stays fixed for lagging installs on older versions; reopens automatically on a newer release or patch, scoped per source.
- **Privacy by default** — stores no IP addresses, user agents, cookies, or user/install IDs.
- **CLI + read-only SQL** — triage from your terminal or query the SQLite schema directly.

## Quick start

Download a binary from [Releases](https://github.com/meoyawn/oops/releases) (Linux `amd64`/`arm64`, macOS `arm64`), or build from source with [mise](https://mise.jdx.dev) and `moon run :build` (writes `.cache/oops`).

```sh
oops serve --data /var/lib/oops --base https://errors.example.com --trust-proxy
oops owner --data /var/lib/oops
```

- Listens on `127.0.0.1:8791` (`--listen` to override); put a TLS reverse proxy in front.
- `oops owner` prints the dashboard sign-in key; re-running rotates it and signs out browsers.
- `--trust-proxy` reads caller IPs from `X-Forwarded-For` for rate limiting only (never stored).
- Nightly and on `SIGUSR1`, writes `oops.backup.sqlite` beside the live DB (back up that file, plus `symbols/`).

## Send errors

No credentials required. Full contract: [api/openapi.yaml](api/openapi.yaml) (also served at `/openapi.yaml`).

```sh
curl https://errors.example.com/v1/reports --json '{
  "platform": "ios", "version": "2.4.1", "build": "8f3c2d1",
  "errors": [{
    "type": "StateError",
    "message": "The basket is empty",
    "place": "checkout: paying",
    "stack": "#0      checkout (package:shop/checkout.dart:18:5)"
  }]
}'
```

### Dart & Flutter

```yaml
dependencies:
  oops:
    git:
      url: https://github.com/meoyawn/oops.git
      path: sdk/dart
      ref: v0.1.4
```

```dart
final oops = Oops(Uri.parse('https://errors.example.com'), version: '2.4.1', build: commit);

FlutterError.onError = (d) => oops.report(d.exception, d.stack, handled: false);
PlatformDispatcher.instance.onError = (error, stack) {
  oops.report(error, stack, handled: false);
  return true;
};

// Caught errors:
oops.report(error, stack, place: 'checkout: paying');
```

Deduplicates repeated errors with a count (sent at most once per minute). Pass `allowed` to gate reporting and `scrub` to strip sensitive text.

### Browser & JavaScript runtimes

```sh
pnpm add "github:meoyawn/oops#v0.1.4&path:/sdk/browser"
```

```ts
import { oops } from "oops"

const tracker = oops({ server: "https://errors.example.com", version: "2.4.1", build: commit })
// Uncaught errors and unhandled rejections are captured automatically in browsers.
tracker.report(error, "basket: adding")
```

For server runtimes (Bun, Node, Cloudflare Workers), pass `source`, `platform`, `system`, `uncaught: false`, and optionally a custom `fetch`.

## Builds & source maps

Create an `upload` key under **Keys** in the dashboard (upload-only; cannot read issues), set `OOPS_URL` and `OOPS_KEY` in CI, and register each build after compiling:

```sh
oops build "$GITHUB_SHA" --platform web --version 2.4.1 \
  --revision "$GITHUB_SHA" --repository "https://github.com/$GITHUB_REPOSITORY" \
  --root package:shop/=lib/ \
  build/web/main.dart.js.map \
  build/web/main.dart.wasm.map=main.dart.64fe297f.wasm
```

- Pass the same ID as `build` in reports.
- Source maps are keyed by their built filename (strip `.map`, or rename with `map=built-file`).
- `--root` maps frame file prefixes to repository paths for source links and issue grouping.

## CLI & SQL

```sh
oops login https://errors.example.com    # approve the code in the dashboard; `oops logout` revokes it
oops issues                              # open issues, last seen first
oops issues --platform ios --search checkout
oops show 12                             # latest stack and reports
oops fix 12                              # or: ignore 12, reopen 12 (supports --version / --patch)
oops builds                              # registered builds
oops sql 'SELECT version, sum(count) FROM tallies GROUP BY 1'
```

Add `--json` for raw JSON output, or run `oops sql .schema` to inspect the SQLite tables.

## Develop

```sh
moon run :check        # lint, type check, and e2e tests against the real binary
cd web && aube run dev # dashboard dev server on :5173
```

## License

[MIT](LICENSE)
