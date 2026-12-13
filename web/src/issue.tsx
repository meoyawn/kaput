import { createMemo, createSignal, For, refresh, Show } from "solid-js"
import {
  type Build,
  day,
  type Detail,
  type Frame,
  get,
  moment,
  post,
  type ReportRead,
  sourceLink,
  type State,
} from "./api.ts"
import { title } from "./issues.tsx"
import { Act, Report } from "./ui.tsx"

export function IssuePage(props: { id: string }) {
  const issue = createMemo(() => get<Detail>(`/api/issues/${props.id}`))
  async function move(state: State) {
    await post(`/api/issues/${props.id}/state`, { state })
    refresh(issue)
  }
  return (
    <Report data={issue}>
      {issue => (
        <article class="detail">
          <header>
            <p class="crumb">
              <a href="/">Issues</a> / #{issue().id}
            </p>
            <h1>{title(issue())}</h1>
            <Show when={issue().place}>
              <p class="place">while {issue().place}</p>
            </Show>
            <div class="actions">
              <span class={["state", issue().state]}>
                {issue().state}
                <Show when={issue().fixedIn}> in {issue().fixedIn}</Show>
              </span>
              <Show when={issue().state !== "fixed"}>
                <Act kind="primary" run={() => move("fixed")}>
                  Mark fixed
                </Act>
              </Show>
              <Show when={issue().state !== "ignored"}>
                <Act run={() => move("ignored")}>Ignore</Act>
              </Show>
              <Show when={issue().state !== "open"}>
                <Act run={() => move("open")}>Reopen</Act>
              </Show>
            </div>
          </header>
          <dl class="facts">
            <Fact name="Times">{issue().count.toLocaleString()}</Fact>
            <Fact name="First seen">
              {day(issue().firstSeen)}
              <small>{issue().firstVersion || "version unknown"}</small>
            </Fact>
            <Fact name="Last seen">
              {day(issue().lastSeen)}
              <small>{issue().lastVersion || "version unknown"}</small>
            </Fact>
            <Fact name="Platforms">
              <Tallies of={issue().platforms} />
            </Fact>
            <Fact name="Versions">
              <Tallies of={issue().versions} />
            </Fact>
            <Show
              when={
                issue().sources.length > 1 ||
                issue().sources.some(each => each.name !== "app")
              }
            >
              <Fact name="From">
                <Tallies of={issue().sources} />
              </Fact>
            </Show>
          </dl>
          <Days days={issue().days} />
          <Reports reports={issue().reports} builds={issue().builds} />
        </article>
      )}
    </Report>
  )
}

const Fact = (props: { name: string; children: unknown }) => (
  <div>
    <dt>{props.name}</dt>
    <dd>{props.children as never}</dd>
  </div>
)

const Tallies = (props: {
  of: readonly { name: string; count: number }[]
}) => (
  <For each={props.of}>
    {each => (
      <span class="chip">
        {each.name || "unknown"} ×{each.count.toLocaleString()}
      </span>
    )}
  </For>
)

/** The days it happened, as bars a screen reader reads as a list. */
function Days(props: { days: readonly { name: string; count: number }[] }) {
  const most = () => Math.max(1, ...props.days.map(each => each.count))
  return (
    <Show when={props.days.length > 1}>
      <ol class="days" aria-label="Times a day">
        <For each={props.days}>
          {each => (
            <li
              title={`${each.name}: ${each.count}`}
              style={{ "--share": each.count / most() }}
            >
              <span class="visually-hidden">
                {each.name}: {each.count}
              </span>
            </li>
          )}
        </For>
      </ol>
    </Show>
  )
}

/** The reports, one open at a time: the latest at first. */
function Reports(props: {
  reports: readonly ReportRead[]
  builds: Record<string, Build>
}) {
  const [open, setOpen] = createSignal(0)
  const shown = () => props.reports[open()]
  return (
    <Show when={shown()}>
      {shown => (
        <>
          <section>
            <h2>Stack</h2>
            <p class="origin">{origin(shown(), props.builds)}</p>
            <Show when={shown().message}>
              <p class="message">{shown().message}</p>
            </Show>
            <Stack report={shown()} build={props.builds[shown().build]} />
          </section>
          <Show when={shown().context && Object.keys(shown().context!).length > 0}>
            <section>
              <h2>Context</h2>
              <pre class="context">
                {JSON.stringify(shown().context, null, 2)}
              </pre>
            </section>
          </Show>
          <section>
            <h2>Latest reports</h2>
            <ul class="reports">
              <For each={props.reports}>
                {(report, index) => (
                  <li>
                    <button
                      type="button"
                      aria-pressed={open() === index() ? "true" : "false"}
                      onClick={() => setOpen(index())}
                    >
                      <span>{moment(report.received)}</span>
                      <span>{origin(report, props.builds)}</span>
                      <span class="number">×{report.count}</span>
                    </button>
                  </li>
                )}
              </For>
            </ul>
          </section>
        </>
      )}
    </Show>
  )
}

/** What a report came from. */
function origin(report: ReportRead, builds: Record<string, Build>) {
  const built = builds[report.build]
  return [
    report.source,
    report.platform,
    report.system,
    report.version,
    built
      ? `${built.patch > 0 ? `patch ${built.patch}, ` : ""}commit ${built.revision.slice(0, 8)}`
      : report.build && `build ${report.build}`,
    !report.handled && "uncaught",
  ]
    .filter(Boolean)
    .join(" · ")
}

function Stack(props: { report: ReportRead; build: Build | undefined }) {
  const [all, setAll] = createSignal(false)
  const own = () => props.report.frames.some(frame => !frame.library)
  const frames = () =>
    all() || !own()
      ? props.report.frames
      : props.report.frames.filter(frame => !frame.library)
  return (
    <Show
      when={props.report.frames.length > 0}
      fallback={
        <p class="quiet">
          {props.report.stack ? (
            <pre>{props.report.stack}</pre>
          ) : (
            "This report came with no stack."
          )}
        </p>
      }
    >
      <ol class="stack">
        <For each={frames()}>
          {frame => <Line frame={frame} build={props.build} />}
        </For>
      </ol>
      <Show when={own() && props.report.frames.some(frame => frame.library)}>
        <button
          type="button"
          class="button quiet"
          onClick={() => setAll(!all())}
        >
          {all() ? "Hide library frames" : "Show library frames"}
        </button>
      </Show>
    </Show>
  )
}

function Line(props: { frame: Frame; build: Build | undefined }) {
  const where = () =>
    props.frame.line > 0
      ? `${props.frame.file}:${props.frame.line}`
      : props.frame.file
  const link = () => sourceLink(props.frame, props.build)
  return (
    <li class={{ library: !!props.frame.library }}>
      <code class="function">{props.frame.function || "(anonymous)"}</code>
      <Show when={link()} fallback={<code class="where">{where()}</code>}>
        {link => (
          <a class="where" href={link()} target="_blank" rel="noreferrer">
            <code>{where()}</code>
          </a>
        )}
      </Show>
      <Show when={props.frame.built && !props.frame.resolved}>
        <span class="chip warn">no source map</span>
      </Show>
    </li>
  )
}
