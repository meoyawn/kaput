import { createSignal } from "solid-js"

const [current, setCurrent] = createSignal(new URL(location.href))

addEventListener("popstate", () => setCurrent(new URL(location.href)))

/** The address the dashboard is showing. */
export const url = current

export function go(to: string, replace = false) {
  const next = new URL(to, location.href)
  if (replace) history.replaceState(null, "", next)
  else history.pushState(null, "", next)
  setCurrent(next)
  if (!replace) scrollTo(0, 0)
}

/** Lets links move inside the dashboard, unless the click asks for a new tab. */
export function follow(event: MouseEvent) {
  if (event.defaultPrevented || event.button !== 0) return
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
  const link = (event.target as Element).closest("a")
  if (!link || link.target || link.origin !== location.origin) return
  event.preventDefault()
  go(link.href)
}
