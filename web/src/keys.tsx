import { createMemo, createSignal, For, refresh, Show } from "solid-js"
import { ago, day, get, type Key, type Login, post, remove } from "./api.ts"
import { go } from "./router.ts"
import { Act, Copyable, Empty, Notice, Report } from "./ui.tsx"

const SCOPES = {
  issues: "Reads issues and sorts them: a command line",
  upload: "Only adds builds and source maps: CI",
}

export function KeysPage() {
  const keys = createMemo(() => get<Key[]>("/api/keys"))
  const [made, setMade] = createSignal<Key | null>(null)
  async function make(event: SubmitEvent) {
    event.preventDefault()
    const form = event.target as HTMLFormElement
    const fields = new FormData(form)
    setMade(
      await post<Key>("/api/keys", {
        name: fields.get("name"),
        scope: fields.get("scope"),
      }),
    )
    form.reset()
    refresh(keys)
  }
  async function revoke(id: number) {
    await remove(`/api/keys/${id}`)
    refresh(keys)
  }
  return (
    <div class="keys">
      <h1>Keys</h1>
      <p class="quiet">
        A program holds a key of its own, never the owner key. On your own
        computer, <code>crashjar login {location.origin}</code> makes one and
        asks you here. For CI, make an upload key and keep it in the CI's
        secrets as <code>CRASHJAR_KEY</code>.
      </p>
      <form class="new-key" onSubmit={make}>
        <label class="field">
          Name
          <input name="name" required maxlength="60" placeholder="release workflow" />
        </label>
        <label class="field">
          It may
          <select name="scope">
            <For each={Object.entries(SCOPES)}>
              {([scope, may]) => <option value={scope}>{may}</option>}
            </For>
          </select>
        </label>
        <button type="submit" class="button primary">
          Make a key
        </button>
      </form>
      <Show when={made()}>
        {made => (
          <Notice kind="info">
            <p>
              The key of <strong>{made().name}</strong>. It is shown this once.
            </p>
            <Copyable text={made().secret ?? ""} label="the key" />
          </Notice>
        )}
      </Show>
      <Report data={keys}>
        {keys => (
          <Show
            when={keys().length > 0}
            fallback={<Empty title="No keys yet">Nothing but this dashboard reads the errors.</Empty>}
          >
            <table>
              <thead>
                <tr>
                  <th>Name</th>
                  <th>It may</th>
                  <th>Made</th>
                  <th>Last used</th>
                  <th />
                </tr>
              </thead>
              <tbody>
                <For each={keys()}>
                  {key => (
                    <tr>
                      <td>{key.name}</td>
                      <td>{SCOPES[key.scope as keyof typeof SCOPES]}</td>
                      <td>{day(key.created)}</td>
                      <td>{key.used ? ago(key.used) : "never"}</td>
                      <td>
                        <Act
                          kind="danger"
                          confirm={`Revoke the key of ${key.name}? What holds it stops working.`}
                          run={() => revoke(key.id)}
                        >
                          Revoke
                        </Act>
                      </td>
                    </tr>
                  )}
                </For>
              </tbody>
            </table>
          </Show>
        )}
      </Report>
    </div>
  )
}

/** A command line asked to be let in: the owner checks the code and answers. */
export function LoginPage(props: { id: string }) {
  const login = createMemo(() => get<Login>(`/api/logins/${props.id}`))
  const [answered, setAnswered] = createSignal("")
  async function approve() {
    await post(`/api/logins/${props.id}/approve`)
    setAnswered("It is in. You can close this page.")
  }
  async function refuse() {
    await remove(`/api/logins/${props.id}`)
    go("/")
  }
  return (
    <div class="login">
      <Show when={!answered()} fallback={<Notice kind="info">{answered()}</Notice>}>
        <Report data={login}>
          {login => (
            <>
              <h1>Let a command line in?</h1>
              <p>
                <strong>{login().name}</strong> asks to read the issues here
                and sort them. Its terminal shows this code:
              </p>
              <p class="code">{login().code}</p>
              <p class="quiet">
                Approve only if you just ran <code>crashjar login</code> and
                the code is the same.
              </p>
              <div class="actions">
                <Act kind="primary" run={approve}>
                  Approve
                </Act>
                <Act run={refuse}>Refuse</Act>
              </div>
            </>
          )}
        </Report>
      </Show>
    </div>
  )
}
