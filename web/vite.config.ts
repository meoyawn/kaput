import solid from "@solidjs/vite-plugin"
import { defineConfig } from "vite"

const server = "http://localhost:8791"

export default defineConfig({
  plugins: [solid()],
  // Everything but the dashboard itself is the binary's.
  server: { proxy: { "/api": server, "/v1": server } },
})
