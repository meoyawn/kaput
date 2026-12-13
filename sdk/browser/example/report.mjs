// Runs into an error and tells the crashjar server at the address given: what
// the server's own tests run, under Node, to see the SDK's report arrive.
import { crashjar } from "../dist/index.js"

const jar = crashjar({ server: process.argv[2], version: "2.0.0", build: "def5678" })

function addToBasket(item) {
  return item.price.amount
}

try {
  addToBasket({})
} catch (error) {
  jar.report(error, "basket: adding")
  jar.report(error, "basket: adding")
}
await jar.close()
