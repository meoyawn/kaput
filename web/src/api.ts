import type {
  Build,
  Frame,
  Issue,
  IssueDetail,
  Key,
  Login,
  ReportRead,
  Session,
  State,
} from "./gen/types.ts"

export type { Build, Frame, Issue, Key, Login, ReportRead, Session, State }

/** An issue whole; its builds are the ones its reports name, by ID. */
export type Detail = Omit<IssueDetail, "builds"> & {
  builds: Record<string, Build>
}

async function call<T>(
  method: string,
  path: string,
  body?: unknown,
): Promise<T> {
  const response = await fetch(path, {
    method,
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  }).catch((cause: unknown) => {
    throw new Error("The server cannot be reached. Try again in a moment.", {
      cause,
    })
  })
  const answer: unknown = await response.json().catch(() => null)
  if (response.ok) return answer as T
  const said = (answer as { error?: string } | null)?.error
  throw new Error(said ?? `The server answered ${response.status}.`, {
    cause: response.status,
  })
}

export const get = <T>(path: string) => call<T>("GET", path)

export const post = <T = unknown>(path: string, body: unknown = {}) =>
  call<T>("POST", path, body)

export const remove = (path: string) => call<unknown>("DELETE", path)

/** An error's text as a sentence for a person. */
export function sentence(error: unknown) {
  const text = error instanceof Error ? error.message : String(error)
  const first = text.charAt(0).toUpperCase() + text.slice(1)
  return /[.!?]$/.test(first) ? first : `${first}.`
}

const DAY = 86_400_000

/** How long ago, in a word or two. */
export function ago(at: string) {
  const since = Date.now() - new Date(at).getTime()
  if (since < 60_000) return "now"
  if (since < 3_600_000) return `${Math.floor(since / 60_000)}m ago`
  if (since < DAY) return `${Math.floor(since / 3_600_000)}h ago`
  return `${Math.floor(since / DAY)}d ago`
}

export const day = (at: string) =>
  new Date(at).toLocaleDateString(undefined, {
    year: "numeric",
    month: "short",
    day: "numeric",
  })

export const moment = (at: string) =>
  new Date(at).toLocaleString(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  })

/** Where a person reads a frame's line at its build's commit, when the build says. */
export function sourceLink(frame: Frame, build: Build | undefined) {
  if (!build?.repository || !build.revision || frame.line === 0) return null
  for (const [prefix, folder] of Object.entries(
    build.roots as Record<string, string>,
  )) {
    if (!frame.file.startsWith(prefix)) continue
    const path = folder + frame.file.slice(prefix.length)
    return `${build.repository}/blob/${build.revision}/${path}#L${frame.line}`
  }
  return null
}
