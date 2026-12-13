// Reports the errors a JavaScript program runs into to a kaput server
// (`POST /v1/reports` of its openapi.yaml). No dependencies, and nothing that
// says who uses it: no cookie, no ID. What a message may say of them is the
// program's to cut out, with `scrub`.
import type { Kind, Platform, Report, ReportedError } from "./gen/types.ts"

export type Options = {
  /** The server's origin, such as `https://errors.example.com`. */
  server: string
  /** Which part of the product this is. Default: `website`. */
  source?: string
  /** Where this program runs. Default: `web`. */
  platform?: Platform
  version?: string
  /** The build's ID, as its CI gave it to `kaput build`, such as its commit. */
  build?: string
  /** The runtime or OS, such as `Bun 1.3` or `Cloudflare Workers`. Left out on browsers, User-Agent names it. */
  system?: string
  /** Whether reports may go, now. Default: always. */
  allowed?: () => boolean
  /** Cuts out of a message, and of a place, what could say who uses the program. Default: its first line. */
  scrub?: (text: string) => string
  /** Report what nothing caught: `error` and `unhandledrejection` events. Default: true. */
  uncaught?: boolean
  /** Errors wait this long for others to go with them. Default: 5 seconds. */
  gatherMs?: number
  /** Reports go no closer together than this. Default: a minute. */
  apartMs?: number
  /** Custom `fetch` implementation, e.g. unwrapped fetch in a Cloudflare Worker. */
  fetch?: typeof fetch
}

export type ReportOptions = {
  /** False for an error nothing caught. Default: true. */
  handled?: boolean
  /** Error, crash, or hang. Default: `error`. */
  kind?: Kind
  /** Optional structured diagnostic snapshot (up to 16 KiB as JSON). */
  context?: { [key: string]: unknown }
}

export type Kaput = {
  /** Reports an error; `place` says what the program was doing. */
  report(error: unknown, place?: string, options?: ReportOptions): void
  /** Sends what waits, now. */
  flush(): Promise<void>
  /** Sends what waits and stops listening. */
  close(): Promise<void>
}

/** What the server takes at once, and of each field. */
const MOST_AT_ONCE = 20
const MOST_WAITING = 60
const TYPE = 100
const MESSAGE = 500
const PLACE = 200
const STACK = 16000
const CONTEXT = 16000

const cut = (text: string, length: number) =>
  text.length <= length ? text : `${text.slice(0, length - 1)}…`

function utf8Length(text: string): number {
  return new TextEncoder().encode(text).length
}

/** Keeps only JSON-safe entries and trims oversized context objects to {@link CONTEXT} UTF-8 bytes. */
function boundContext(
  context: { [key: string]: unknown } | undefined,
): { [key: string]: unknown } | undefined {
  if (!context || typeof context !== "object" || Array.isArray(context))
    return undefined
  let parsed: { [key: string]: unknown }
  try {
    const serialized = JSON.stringify(context)
    if (!serialized || serialized === "{}") return undefined
    parsed = JSON.parse(serialized) as { [key: string]: unknown }
    if (utf8Length(serialized) <= CONTEXT) return parsed
  } catch {
    return undefined
  }
  const fitted: { [key: string]: unknown } = {}
  for (const [key, value] of Object.entries(parsed)) {
    fitted[key] = value
    if (utf8Length(JSON.stringify(fitted)) > CONTEXT) delete fitted[key]
  }
  return Object.keys(fitted).length > 0 ? fitted : undefined
}

const firstLine = (text: string) => (text.split("\n")[0] ?? "").trim()

/** A link's query may say what its reader looks at. */
const withoutQueries = (stack: string) =>
  stack.replace(/(\bhttps?:\/\/[^\s?"'<>]+)\?[^\s"'<>):]*/g, "$1?…")

export function kaput(options: Options): Kaput {
  const allowed = options.allowed ?? (() => true)
  const scrub = options.scrub ?? firstLine
  const gather = options.gatherMs ?? 5000
  const apart = options.apartMs ?? 60_000
  const send = options.fetch ?? fetch
  const inBrowser = typeof document !== "undefined"
  /** What waits to be sent, by what tells one error from another, oldest first. */
  const waiting = new Map<string, ReportedError>()
  let timer: ReturnType<typeof setTimeout> | undefined
  let sent = 0
  let closed = false

  function add(
    error: unknown,
    place: string | undefined,
    handled: boolean,
    kind?: Kind,
    context?: { [key: string]: unknown },
  ) {
    if (closed || !allowed()) return
    const known = error instanceof Error
    const type = cut(
      (known ? error.name : typeof error === "object" ? "Object" : typeof error) ||
        "Error",
      TYPE,
    )
    const said = scrub(known ? error.message : String(error))
    const effectiveKind = kind && kind !== "error" ? kind : undefined
    const cleanContext = boundContext(context)
    const report: ReportedError = {
      ...(effectiveKind ? { kind: effectiveKind } : {}),
      type,
      ...(said && said !== type ? { message: cut(said, MESSAGE) } : {}),
      ...(place ? { place: cut(scrub(place), PLACE) } : {}),
      ...(known && error.stack
        ? { stack: cut(withoutQueries(error.stack), STACK) }
        : {}),
      ...(handled ? {} : { handled: false }),
      ...(cleanContext ? { context: cleanContext } : {}),
    }
    const key = `${effectiveKind ?? ""}\n${report.type}\n${report.place}\n${report.message}\n${handled}`
    const before = waiting.get(key)
    if (before) {
      before.count = (before.count ?? 1) + 1
      if (cleanContext) before.context = cleanContext
    } else if (waiting.size < MOST_WAITING) {
      waiting.set(key, report)
    }
    schedule()
  }

  function schedule() {
    if (timer !== undefined || waiting.size === 0 || closed) return
    const next = sent === 0 ? gather : apart - (Date.now() - sent)
    timer = setTimeout(
      () => {
        timer = undefined
        void flush()
      },
      Math.max(next, gather),
    )
    // Don't keep a server or script alive just for a queued error batch.
    const handle: unknown = timer
    if (
      typeof handle === "object" &&
      handle !== null &&
      "unref" in handle &&
      typeof handle.unref === "function"
    )
      handle.unref()
  }

  async function flush() {
    clearTimeout(timer)
    timer = undefined
    // Turned off meanwhile: nothing of it goes.
    if (!allowed()) return waiting.clear()
    if (waiting.size === 0) return
    const errors = [...waiting.entries()].slice(0, MOST_AT_ONCE)
    for (const [key] of errors) waiting.delete(key)
    sent = Date.now()
    const body: Report = {
      source: options.source ?? "website",
      platform: options.platform ?? "web",
      ...(options.version ? { version: options.version } : {}),
      ...(options.build ? { build: options.build } : {}),
      ...(options.system ? { system: options.system } : {}),
      errors: errors.map(([, error]) => error),
    }
    try {
      await send(new URL("/v1/reports", options.server), {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
        ...(inBrowser
          ? {
              // The page may be on its way out.
              keepalive: true,
              credentials: "omit",
              referrerPolicy: "no-referrer",
            }
          : {}),
      })
    } catch {
      // Lost: reporting errors must never be one.
    }
    schedule()
  }

  const onError = (event: ErrorEvent) =>
    add(event.error ?? event.message, undefined, false)
  const onRejection = (event: PromiseRejectionEvent) =>
    add(event.reason, "unhandled rejection", false)
  const onHide = () => void flush()
  const listens =
    options.uncaught !== false && inBrowser && typeof addEventListener === "function"
  if (listens) {
    addEventListener("error", onError)
    addEventListener("unhandledrejection", onRejection)
    addEventListener("pagehide", onHide)
  }

  return {
    report: (error, place, reportOptions) =>
      add(
        error,
        place,
        reportOptions?.handled ?? true,
        reportOptions?.kind,
        reportOptions?.context,
      ),
    flush,
    async close() {
      await flush()
      closed = true
      clearTimeout(timer)
      if (!listens) return
      removeEventListener("error", onError)
      removeEventListener("unhandledrejection", onRejection)
      removeEventListener("pagehide", onHide)
    },
  }
}
