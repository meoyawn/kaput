import type { JSX } from "@solidjs/web"
import { createSignal, Errored, isPending, Loading, Show } from "solid-js"
import { sentence } from "./api.ts"

/** A page's data: a quiet skeleton at first, the last render while it reloads, the error when it fails. */
export function Report<T>(props: {
  data: () => T
  children: (data: () => T) => JSX.Element
}) {
  return (
    <Errored
      fallback={(error, reset) => (
        <Notice kind="error">
          <p>{sentence(error())}</p>
          <button type="button" class="button" onClick={reset}>
            Try again
          </button>
        </Notice>
      )}
    >
      <Loading fallback={<Skeleton />}>
        <div
          class={{ report: true, reloading: isPending(() => props.data()) }}
          aria-busy={isPending(() => props.data()) ? "true" : "false"}
        >
          {props.children(() => props.data())}
        </div>
      </Loading>
    </Errored>
  )
}

const Skeleton = () => (
  <div class="skeleton" aria-busy="true">
    <span class="visually-hidden">Loading</span>
    <div />
    <div />
    <div />
  </div>
)

export const Notice = (props: {
  kind: "error" | "info"
  children: JSX.Element
}) => (
  <div
    class={["notice", props.kind]}
    role={props.kind === "error" ? "alert" : undefined}
  >
    {props.children}
  </div>
)

export const Empty = (props: { title: string; children: JSX.Element }) => (
  <div class="empty">
    <h3>{props.title}</h3>
    <p>{props.children}</p>
  </div>
)

/** A button that runs something on the server, and says what went wrong. */
export function Act(props: {
  run: () => Promise<unknown>
  children: JSX.Element
  kind?: "primary" | "danger" | "quiet"
  confirm?: string
}) {
  const [busy, setBusy] = createSignal(false)
  const [failed, setFailed] = createSignal("")
  async function act() {
    if (props.confirm && !confirm(props.confirm)) return
    setBusy(true)
    setFailed("")
    try {
      await props.run()
    } catch (error) {
      setFailed(sentence(error))
    } finally {
      setBusy(false)
    }
  }
  return (
    <>
      <button
        type="button"
        class={["button", props.kind]}
        disabled={busy()}
        aria-busy={busy() ? "true" : "false"}
        onClick={act}
      >
        {props.children}
      </button>
      <Show when={failed()}>
        <span class="failed" role="alert">
          {failed()}
        </span>
      </Show>
    </>
  )
}

/** Text that is only useful copied. */
export function Copyable(props: { text: string; label: string }) {
  const [copied, setCopied] = createSignal(false)
  async function copy() {
    await navigator.clipboard.writeText(props.text)
    setCopied(true)
    setTimeout(() => setCopied(false), 2000)
  }
  return (
    <div class="copyable">
      <code>{props.text}</code>
      <button
        type="button"
        class="button"
        aria-label={`Copy ${props.label}`}
        onClick={copy}
      >
        {copied() ? "Copied" : "Copy"}
      </button>
    </div>
  )
}

export const Mark = () => (
  <svg class="mark" viewBox="0 0 32 32" aria-hidden="true">
    <rect x="9" y="3" width="14" height="4" rx="2" fill="var(--accent)" />
    <path
      d="M8 9h16a3 3 0 0 1 3 3v13a4 4 0 0 1-4 4H9a4 4 0 0 1-4-4V12a3 3 0 0 1 3-3z"
      fill="var(--accent)"
      opacity="0.25"
    />
    <path d="M17.5 12 12 19h3.5L14 26l6-8h-3.6z" fill="var(--hot)" />
  </svg>
)
