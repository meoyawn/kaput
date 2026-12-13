import { createMemo, Match, refresh, Show, Switch } from "solid-js"
import { get, post, type Session } from "./api.ts"
import { IssuePage } from "./issue.tsx"
import { IssuesPage } from "./issues.tsx"
import { KeysPage, LoginPage } from "./keys.tsx"
import { follow, url } from "./router.ts"
import { SignInPage } from "./sign-in.tsx"
import { Mark, Report } from "./ui.tsx"

export function App() {
  const session = createMemo(() => get<Session>("/api/session"))
  const segments = createMemo(() =>
    url().pathname.split("/").filter(Boolean).map(decodeURIComponent),
  )
  async function signOut() {
    await post("/api/sign-out")
    refresh(session)
  }
  return (
    <div class="app" onClick={follow}>
      <Report data={session}>
        {session => (
          <Show when={session().signedIn} fallback={<SignInPage />}>
            <header class="top">
              <a class="brand" href="/">
                <Mark />
                crashjar
              </a>
              <nav>
                <a
                  href="/"
                  aria-current={
                    segments()[0] !== "keys" && segments()[0] !== "login"
                      ? "page"
                      : undefined
                  }
                >
                  Issues
                </a>
                <a
                  href="/keys"
                  aria-current={segments()[0] === "keys" ? "page" : undefined}
                >
                  Keys
                </a>
              </nav>
              <button type="button" class="button quiet" onClick={signOut}>
                Sign out
              </button>
            </header>
            <main>
              <Switch fallback={<IssuesPage />}>
                <Match when={segments()[0] === "issues" && segments()[1]}>
                  {id => <IssuePage id={id()} />}
                </Match>
                <Match when={segments()[0] === "keys"}>
                  <KeysPage />
                </Match>
                <Match when={segments()[0] === "login" && segments()[1]}>
                  {id => <LoginPage id={id()} />}
                </Match>
              </Switch>
            </main>
          </Show>
        )}
      </Report>
    </div>
  )
}
