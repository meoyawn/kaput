import { createSignal, Show } from "solid-js"
import { post, sentence } from "./api.ts"
import { Mark } from "./ui.tsx"

export function SignInPage() {
  const [busy, setBusy] = createSignal(false)
  const [failed, setFailed] = createSignal("")
  async function enter(event: SubmitEvent) {
    event.preventDefault()
    // Read from the form: a password manager may fill it without a word.
    const form = new FormData(event.target as HTMLFormElement)
    setBusy(true)
    setFailed("")
    try {
      await post("/api/sign-in", { key: form.get("password") })
      // A page load after the form is how a password manager knows to save it,
      // and it keeps the address: a command line's link opens right after.
      location.reload()
    } catch (error) {
      setFailed(sentence(error))
      setBusy(false)
    }
  }
  return (
    <main class="door">
      <Mark />
      <h1>crashjar</h1>
      <form class="door-form" method="post" onSubmit={enter}>
        <input
          type="text"
          name="username"
          value="owner"
          autocomplete="username"
          hidden
          readonly
        />
        <label class="field">
          Owner key
          <input
            type="password"
            name="password"
            autocomplete="current-password"
            required
          />
        </label>
        <button
          type="submit"
          class="button primary"
          disabled={busy()}
          aria-busy={busy() ? "true" : "false"}
        >
          Sign in
        </button>
        <Show when={failed()}>
          <span class="failed" role="alert">
            {failed()}
          </span>
        </Show>
      </form>
    </main>
  )
}
