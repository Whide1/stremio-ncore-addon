# Test fixtures

`drizzle.db` is a SQLite database created and migrated by the real TypeScript
stack (better-sqlite3 + Drizzle migrations from `src/server/db/migrations`).
It is read-only test input: tests copy it to a temp dir before opening it.

Contents:

- users `admin` / `admin-pass` (role admin, lang hu, resolutions 720P+1080P,
  token `adminapitoken0000000000000000000`) and `alice` / `alice-pass`
  (role user, lang en, resolutions 2160P, token
  `aliceapitoken0000000000000000000`)
- a session for alice from token `alicesessiontoken000000000000000`, expiring
  2099-01-01T00:00:00Z
- one configuration row (localIp 192.168.1.10, remoteUrl NULL,
  deleteAfterHitnrun true, cron `0 3 * * *`, target local, no TorBox key)

Regenerate from the repo root:

    node --import tsx/esm src/server-go/internal/db/testdata/gen-drizzle-fixture.mts src/server-go/internal/db/testdata/drizzle.db
