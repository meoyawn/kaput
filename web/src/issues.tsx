import { createMemo, For, Show } from "solid-js"
import { ago, get, type Issue, type State } from "./api.ts"
import { go, url } from "./router.ts"
import { Empty, Report } from "./ui.tsx"

const STATES: [State, string][] = [
  ["open", "Open"],
  ["fixed", "Fixed"],
  ["ignored", "Ignored"],
]

const PLATFORMS = ["ios", "android", "macos", "windows", "linux", "web"]

/** What an issue is, in a line. */
export function title(issue: { kind: string; type: string; message: string }) {
  const kind = issue.kind === "error" ? "" : `${issue.kind}: `
  return issue.message ? `${kind}${issue.type}: ${issue.message}` : kind + issue.type
}

export function IssuesPage() {
  const query = () => url().searchParams
  const state = () => query().get("state") ?? "open"
  const issues = createMemo(() => {
    const asked = new URLSearchParams(query())
    asked.set("state", state())
    return get<Issue[]>(`/api/issues?${asked}`)
  })
  /** Changes one filter and keeps the rest. */
  function show(name: string, value: string) {
    const next = new URLSearchParams(query())
    if (value) next.set(name, value)
    else next.delete(name)
    go(next.size > 0 ? `/?${next}` : "/", true)
  }
  function search(event: SubmitEvent) {
    event.preventDefault()
    const form = new FormData(event.target as HTMLFormElement)
    show("q", String(form.get("q") ?? "").trim())
  }
  return (
    <>
      <div class="filters">
        <div class="tabs" role="tablist" aria-label="State">
          <For each={STATES}>
            {each => (
              <button
                type="button"
                role="tab"
                aria-selected={state() === each[0] ? "true" : "false"}
                onClick={() => show("state", each[0])}
              >
                {each[1]}
              </button>
            )}
          </For>
        </div>
        <select
          aria-label="Platform"
          onChange={event => show("platform", event.currentTarget.value)}
        >
          <option value="" selected={!query().get("platform")}>
            Every platform
          </option>
          <For each={PLATFORMS}>
            {each => (
              <option
                value={each}
                selected={query().get("platform") === each}
              >
                {each}
              </option>
            )}
          </For>
        </select>
        <form role="search" onSubmit={search}>
          <input
            type="search"
            name="q"
            aria-label="Search issues"
            placeholder="Search"
            value={query().get("q") ?? ""}
          />
        </form>
      </div>
      <Report data={issues}>
        {issues => (
          <Show
            when={issues().length > 0}
            fallback={
              <Empty title="Nothing here">
                No {state()} issue matches. Errors show up as soon as a program
                reports one.
              </Empty>
            }
          >
            <ul class="issues">
              <For each={issues()}>{issue => <Row issue={issue} />}</For>
            </ul>
          </Show>
        )}
      </Report>
    </>
  )
}

const Row = (props: { issue: Issue }) => (
  <li>
    <a class="issue" href={`/issues/${props.issue.id}`}>
      <span class="what">
        <strong>{title(props.issue)}</strong>
        <code>{props.issue.top || props.issue.place || "no stack"}</code>
      </span>
      <span class="chips">
        <For each={props.issue.sources.filter(source => source !== "app")}>
          {source => <span class="chip">{source}</span>}
        </For>
        <For each={props.issue.platforms}>
          {platform => <span class="chip">{platform}</span>}
        </For>
      </span>
      <span class="number">
        {props.issue.count.toLocaleString()}
        <small>times</small>
      </span>
      <span class="number">
        {ago(props.issue.lastSeen)}
        <small>{props.issue.lastVersion || "version unknown"}</small>
      </span>
    </a>
  </li>
)
