-- One installation is one project: there are no accounts.
-- The owner key signs in to the dashboard and does nothing else.
CREATE TABLE IF NOT EXISTS owner (
  only INTEGER PRIMARY KEY CHECK (only = 1),
  digest TEXT NOT NULL,
  created INTEGER NOT NULL
) STRICT;

-- A browser signed in with the owner key.
CREATE TABLE IF NOT EXISTS sessions (
  token TEXT PRIMARY KEY,
  expires INTEGER NOT NULL
) STRICT;

-- What a program holds instead of the owner key: made in the dashboard, or by `kaput login`.
CREATE TABLE IF NOT EXISTS keys (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  -- 'issues' reads and sorts issues (a person's CLI); 'upload' only adds builds and symbols (CI).
  scope TEXT NOT NULL,
  digest TEXT NOT NULL UNIQUE,
  created INTEGER NOT NULL,
  -- The day it last worked, 0 before the first.
  used INTEGER NOT NULL DEFAULT 0
) STRICT;

-- A CLI asking to be let in: it holds the secret, the owner approves the ID in a browser.
CREATE TABLE IF NOT EXISTS logins (
  id TEXT PRIMARY KEY,
  -- What becomes the key's digest once approved.
  digest TEXT NOT NULL UNIQUE,
  -- Shown by both the CLI and the page, so the owner approves their own.
  code TEXT NOT NULL,
  name TEXT NOT NULL,
  expires INTEGER NOT NULL
) STRICT;

-- What a release's CI said of a build, so a report that names it links to its source.
CREATE TABLE IF NOT EXISTS builds (
  id TEXT PRIMARY KEY,
  source TEXT NOT NULL DEFAULT 'app',
  platform TEXT NOT NULL,
  version TEXT NOT NULL,
  patch INTEGER NOT NULL,
  revision TEXT NOT NULL,
  repository TEXT NOT NULL,
  -- JSON: a frame's file prefix to its folder in the repository.
  roots TEXT NOT NULL,
  created INTEGER NOT NULL
) STRICT;

-- A file that makes a build's stacks readable, kept in symbols/<digest>.
CREATE TABLE IF NOT EXISTS symbols (
  -- The name frames call the file it describes by, such as main.dart.64fe297f.js.
  name TEXT PRIMARY KEY,
  kind TEXT NOT NULL,
  digest TEXT NOT NULL,
  size INTEGER NOT NULL,
  created INTEGER NOT NULL
) STRICT;

-- Reports of one fault.
CREATE TABLE IF NOT EXISTS issues (
  id INTEGER PRIMARY KEY,
  fingerprint TEXT NOT NULL UNIQUE,
  kind TEXT NOT NULL,
  type TEXT NOT NULL,
  message TEXT NOT NULL,
  place TEXT NOT NULL,
  -- The first frame worth reading, as "function (file:line)".
  top TEXT NOT NULL,
  state TEXT NOT NULL,
  -- The highest version (and patch) that stays fixed; a newer one reopens it.
  fixed_in TEXT NOT NULL DEFAULT '',
  first_seen INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  first_version TEXT NOT NULL,
  last_version TEXT NOT NULL,
  count INTEGER NOT NULL
) STRICT;
CREATE INDEX IF NOT EXISTS issues_by_last_seen ON issues (state, last_seen);

-- The latest reports of each issue, whole.
CREATE TABLE IF NOT EXISTS reports (
  id INTEGER PRIMARY KEY,
  issue INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
  received INTEGER NOT NULL,
  source TEXT NOT NULL,
  platform TEXT NOT NULL,
  version TEXT NOT NULL,
  build TEXT NOT NULL,
  system TEXT NOT NULL,
  handled INTEGER NOT NULL,
  message TEXT NOT NULL,
  place TEXT NOT NULL,
  stack TEXT NOT NULL,
  -- JSON: the stack's frames, readable where symbols were at hand.
  frames TEXT NOT NULL,
  count INTEGER NOT NULL,
  -- Optional JSON object with diagnostic details captured when the fault occurred.
  context TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX IF NOT EXISTS reports_by_issue ON reports (issue, id);

-- How often each issue happened, which outlives its reports.
CREATE TABLE IF NOT EXISTS tallies (
  issue INTEGER NOT NULL REFERENCES issues (id) ON DELETE CASCADE,
  day TEXT NOT NULL,
  source TEXT NOT NULL,
  platform TEXT NOT NULL,
  version TEXT NOT NULL,
  count INTEGER NOT NULL,
  PRIMARY KEY (issue, day, source, platform, version)
) STRICT, WITHOUT ROWID;
