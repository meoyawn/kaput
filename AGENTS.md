# crashjar

- `api/openapi.yaml` (OpenAPI 3.2) is the contract. Change it first, then `moon run :codegen`: oasmith
  writes the dashboard's and both SDKs' wire types from it. The SDKs' are committed (a program takes
  an SDK straight from this repository); never edit them by hand.
- One installation is one project: no accounts, no teams, no tenants.
- The owner key signs in to the dashboard and does nothing else. A program holds a key of its own
  with one scope: `issues` reads and sorts, `upload` adds builds and symbols.
- Nothing about people is kept: no caller's address (rate limits read it and forget it), no user
  agent, no ID of an install or a person. The SDKs send none.
- Reporting must never be an error: an SDK drops what it cannot send.
- Storage is SQLite alone, and the binary builds with `CGO_ENABLED=0`.
- Tests are end to end, in `e2e`, against the real binary. Never write unit tests.
- The dashboard is Solid 2 and plain CSS, without a router, a query or a chart library.
- Never commit real data, credentials, or the names of people or of whoever runs an installation.
