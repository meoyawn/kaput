import { render } from "@solidjs/web"
import { App } from "./app.tsx"
import "./app.css"

const root = document.getElementById("root")
if (!root) throw new Error("index.html has no #root")
render(() => <App />, root)
