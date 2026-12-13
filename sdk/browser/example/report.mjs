// Runs into an error and tells the kaput server at the address given: what
// the server's own tests run, under Node, to see the SDK's report arrive.
import { kaput } from "../dist/index.js"

const tracker = kaput({ server: process.argv[2], version: "2.0.0", build: "def5678" })

function addToBasket(item) {
  return item.price.amount
}

try {
  addToBasket({})
} catch (error) {
  tracker.report(error, "basket: adding")
  tracker.report(error, "basket: adding")
}
await tracker.close()
