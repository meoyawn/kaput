# oops

Error tracking in one binary: what broke, where in the source, in which build, and whether it is
back.

A program reports the errors it runs into. oops files each under the issue of its fault, makes
its stack readable with the source maps the build's CI uploaded, and links every frame to its line at
the build's commit. One installation is one project. Everything is kept in one SQLite file.

- **Issues**, not a stream: reports of one fault are one issue, across builds and callers
- **Readable web stacks**: JavaScript and WebAssembly frames, and dart2js's shortened type names,
  from source maps
- **Builds**: a report names its build, and its frames open at that commit
- **Fixed means fixed**: a report from a newer version or patch reopens the issue; lagging installs
  on the fixed version or older do not
- **Nothing about people**: no address is kept, and the SDKs send no ID of an install or a person
- **A command line** to triage with, and read-only SQL for the question it has no command for
- **SDKs** for Dart and Flutter, and for the browser, taken straight from this repository

## Run

Download a binary from [releases](https://github.com/meoyawn/oops/releases) (Linux amd64 and
arm64, macOS arm64; it needs nothing installed), or build it: [mise](https://mise.jdx.dev) pins
every tool, and `moon run :build` writes `.cache/oops`.

```sh
oops serve --data /var/lib/oops --base https://errors.example.com --trust-proxy
oops owner --data /var/lib/oops
```

It listens on `127.0.0.1:8791`; put a proxy with TLS in front of it. `owner` prints the owner key,
which signs in to the dashboard and does nothing else. Run again, it replaces the key and signs
every browser out. `--trust-proxy` reads callers' addresses, which only rate limits use, from
`X-Forwarded-For`.

Every night, and on `SIGUSR1`, it copies the database next to itself as `oops.backup.sqlite`.
Copy that elsewhere, not the live file. Source maps are in `symbols/`.

## Keys

A program never holds the owner key.

- **You, at a terminal:** `oops login https://errors.example.com` prints a link and a code.
  Open the link in a browser signed in to the dashboard, check the code, approve. `oops logout`
  revokes the key it got.
- **CI:** make a key of the upload scope under Keys in the dashboard and give it to the workflow as
  `OOPS_KEY`, with `OOPS_URL`. It can add builds and source maps, and read nothing.

## Send errors

[api/openapi.yaml](api/openapi.yaml), which a server also has at `/openapi.yaml`, is the whole
contract. Reporting takes no credentials:

```sh
curl https://errors.example.com/v1/reports --json '{
  "platform": "ios", "version": "1.2.0", "build": "8f3c2d1",
  "errors": [{"type": "StateError", "message": "The basket is empty", "place": "checkout: paying",
              "stack": "#0      checkout (package:shop/checkout.dart:18:5)"}]
}'
```

### Dart and Flutter

```yaml
dependencies:
  oops:
    git:
      url: https://github.com/meoyawn/oops.git
      path: sdk/dart
      ref: v0.1.3
```

```dart
final oops = Oops(Uri.parse('https://errors.example.com'), version: '1.2.0', build: commit);

FlutterError.onError = (details) => oops.report(details.exception, details.stack, handled: false);
PlatformDispatcher.instance.onError = (error, stack) {
  oops.report(error, stack, handled: false);
  return true;
};

try {
  await pay();
} catch (error, stack) {
  oops.report(error, stack, place: 'checkout: paying');
}
```

The same error many times goes as one with a count, at most once a minute. `allowed` asks the
program whether reports may go; `scrub` cuts out of a message what could say who runs the program.

### Browser and JavaScript runtimes

```sh
aube add "github:meoyawn/oops#v0.1.3&path:/sdk/browser"
```

```ts
import { oops } from "oops"

const jar = oops({ server: "https://errors.example.com", version: "1.2.0", build: commit })
// In a browser, uncaught errors and unhandled rejections are reported from here on.
jar.report(error, "basket: adding")
```

On a server (Bun, Node, Cloudflare Workers), pass `source`, `platform`, `system`, `uncaught: false`,
and optionally a custom `fetch`.

## Tell it of a build

In the release workflow, after the build:

```sh
oops build "$GITHUB_SHA" --platform web --version 1.2.0 \
  --revision "$GITHUB_SHA" --repository "https://github.com/$GITHUB_REPOSITORY" \
  --root package:shop/=lib/ \
  build/web/main.dart.js.map
```

The program sends the same ID as `build`. A source map is kept under the name of the built file it
describes, which is how frames find it: its own name without `.map`, or the name after `=`
(`main.dart.wasm.map=main.dart.64fe297f.wasm`). `--root` says where a frame's file is in the
repository, by how the stack or the source map names it (`package:shop/`, or the folder the build
machine kept it in: `file:///home/runner/work/shop/shop/`). Those frames are the program's own:
named by their path in the repository, linked to their line, and the ones that tell faults apart.

## Read them

```sh
oops issues                      # open ones, the last seen first
oops issues --platform ios --search checkout
oops show 12                     # the issue, its latest stack and reports
oops fix 12                      # or: ignore 12, reopen 12
oops sql 'SELECT version, sum(count) FROM tallies GROUP BY 1'
```

`--json` prints the server's own answer. `oops sql .schema` prints the tables.

## How faults are told apart

By the kind (error, crash, hang), the type, and the first readable frame outside the language's and
the framework's own code, without its line number. So a fault keeps its issue from one build to the
next, and whatever called into it. When the stack says nothing readable (none was sent, or its
build has no source map), the place the program named tells faults apart, with its numbers taken
out.

## Develop

```sh
moon run :check   # lint, type checks, and the end-to-end tests against the real binary
```
