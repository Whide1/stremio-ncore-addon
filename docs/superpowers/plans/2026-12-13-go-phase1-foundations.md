# Go Server Phase 1 (Foundations) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The Go server in `src/server-go` opens the same SQLite database as the TS server and serves the auth, user and config API with the same paths, status codes and JSON shapes.

**Architecture:** One `database/sql` handle on pure-Go SQLite, migrated by goose from a baseline migration that matches the schema the TS server's Drizzle migrations end at. Existing databases are adopted in place: the Go server checks that every Drizzle migration was applied, then goose records the baseline; Drizzle's `__drizzle_migrations` table is left untouched and never written to. Domain packages under `internal/` own their SQL and types; HTTP handlers are plain `http.Handler`s mounted on the chi router in `router.go`.

**Tech Stack:** Go 1.27.5, `github.com/go-chi/chi/v5`, `github.com/pressly/goose/v3`, `github.com/go-chi/cors`, `modernc.org/sqlite`, `golang.org/x/crypto/bcrypt`, `github.com/robfig/cron/v3` (cron validation only), `log/slog`.

**Spec:** Planning doc "Go server rewrite plan" (https://claude.ai/artifact/VYdYZE2AQtSawiBCAXJzax), Phase 1. The TS sources named in each task are the behavioural spec: when this plan and the TS code disagree on a status, message or column format, the TS code wins.

## Global Constraints

- All Go work lives in `src/server-go`; module `github.com/Whide1/stremio-ncore-addon/src/server-go`, `go 1.27.5`. Run every `go` command from `src/server-go`.
- Do not modify anything under `src/server` or `src/client`.
- No cgo: the SQLite driver is `modernc.org/sqlite` (driver name `"sqlite"`).
- Plain `database/sql` with hand-written SQL. No ORM, no sqlc (decided for Phase 1; revisit if the SQL grows).
- Database file: `<ADDON_DIR>/config/sna.db`; create the `config` dir if missing.
- Migrations: goose only, version table `goose_db_version`. The Go server never reads Drizzle migration files and never writes `__drizzle_migrations`.
- Open with `_pragma=foreign_keys(1)` and `_pragma=busy_timeout(5000)`, and `db.SetMaxOpenConns(1)` (better-sqlite3 has foreign keys on; one connection avoids `SQLITE_BUSY`).
- Column encodings (must match Drizzle exactly):
  - `users.token_rotated_at`: integer **unix seconds**.
  - `sessions.expires_at`: integer **unix milliseconds**.
  - `users.preferred_resolutions`: JSON text array, e.g. `["720P","1080P"]`.
  - booleans (`configuration.delete_after_hitnrun`): integer `0`/`1`.
- Enum values: roles `admin`, `user`; languages `en`, `hu`; resolutions `480P`, `540P`, `576P`, `720P`, `1080P`, `2160P`; download targets `local`, `torbox`.
- Tokens (session tokens and user API tokens): 20 random bytes, base32 RFC 4648 lowercase, no padding (32 chars). Session row id = lowercase hex SHA-256 of the token.
- Passwords: bcrypt cost 10. Must verify existing bcryptjs (`$2b$`) hashes.
- Sessions: lifetime 20 days; when less than 10 days remain on a valid session, extend it to now + 20 days. Cookie `session`, `HttpOnly`, `Path=/`, `SameSite=Strict`, `Expires` = session expiry.
- Error bodies: errors raised as Hono `HTTPException`/`AppError` in TS are **plain text** (the message, or empty body when TS gives none). Errors TS returns via `c.json(...)` stay JSON. Request-validation failures return `400` with a plain-text message (deliberate divergence from zod's JSON; the client only displays the text).
- CORS on every route: allow origin `*`, methods `GET, HEAD, PUT, POST, DELETE, PATCH`, echo requested headers (Hono `cors()` defaults).
- Log levels accepted by `LOG_LEVEL`: `debug`, `info`, `warn`, `error`, `fatal` (fix the current list in `internal/env`).

## Review Focus

1. A `sna.db` created and migrated by the TS server is opened by the Go server: the schema is unchanged, every row reads back correctly. (Task 3)
2. A database last migrated by an older TS release (some Drizzle migrations missing) fails fast with an upgrade message instead of half-migrating. (Task 2)
3. An existing user logs in with a password hashed by bcryptjs, and a session cookie issued by the TS server still authenticates. (Tasks 4, 5)
4. Deleting a user removes their sessions (foreign keys must actually be on). (Task 6)
5. Malformed JSON, unknown enum values, empty `preferredResolutions`, or a bad cron string return `400`, never `500`. (Tasks 6, 7)

---

## File Structure

```
src/server-go/
  main.go                       wiring: env, logger, db, router, servers   (modify)
  router.go                     chi router, CORS, mounts module routes       (modify)
  internal/env/env.go           fix log levels                              (modify)
  internal/logging/logging.go   slog setup
  internal/httpx/httpx.go       error type, JSON/text writers, Handle adapter, DecodeJSON
  internal/db/db.go             Open (pragmas, pool), path helper
  internal/db/migrate.go        goose runner
  internal/db/legacy.go         check that an existing Drizzle-migrated DB is fully up to date
  internal/db/migrations/       goose migrations, starting with 00001_baseline.sql
  internal/db/testdata/drizzle.db           fixture created by the TS stack
  internal/db/testdata/gen-drizzle-fixture.mts  script that regenerates it
  internal/user/                User model, enums, store, passwords, tokens
  internal/auth/                sessions, middleware, login/logout handlers
  internal/userapi/             /api/users handlers
  internal/torbox/              ValidateKey only (rest of the client is Phase 3)
  internal/config/              config model, store, validation, /api/config handlers
.github/workflows/ci.yml        add Go job                                   (modify)
```

`userapi` is separate from `user` because `auth` imports `user`, and the user handlers import `auth`.

---

### Task 1: HTTP helpers

**Files:**

- Create: `src/server-go/internal/httpx/httpx.go`, `src/server-go/internal/httpx/httpx_test.go`

**Interfaces:**

- Produces:
  - `type Error struct { Status int; Message string; Cause error }` implementing `error` and `Unwrap() error`.
  - `func Errorf(status int, format string, args ...any) *Error`
  - `type HandlerFunc func(w http.ResponseWriter, r *http.Request) error`
  - `func Handle(h HandlerFunc) http.HandlerFunc` — on `*Error` (via `errors.As`) writes `text/plain; charset=UTF-8` with `Status` and `Message`; on any other error logs it with `slog.Error` and writes `500` with `err.Error()` as text (mirrors TS `onErrorHandler`).
  - `func WriteJSON(w http.ResponseWriter, status int, v any)` — `application/json`.
  - `func DecodeJSON(r *http.Request, dst any) error` — `DisallowUnknownFields` off, body limit 1 MiB; on malformed JSON or wrong types returns `*Error{Status: 400, Message: "Invalid request body: <detail>"}`.

- [ ] **Step 1: Write failing tests** in `httpx_test.go`:
  - `TestHandleHTTPError`: handler returns `Errorf(401, "Incorrect credentials")` → status 401, body `Incorrect credentials`, content type starts with `text/plain`.
  - `TestHandleEmptyMessage`: `&Error{Status: 401}` → 401, empty body.
  - `TestHandleWrappedError`: `fmt.Errorf("x: %w", Errorf(404, "nope"))` → 404 `nope`.
  - `TestHandleUnknownError`: `errors.New("boom")` → 500 `boom`.
  - `TestDecodeJSONMalformed`: body `{"a":` → returned error is `*Error` with Status 400.
  - `TestDecodeJSONWrongType`: `{"a":1}` into `struct{A string \`json:"a"\`}` → 400.
- [ ] **Step 2:** `go test ./internal/httpx/` → FAIL (package does not compile).
- [ ] **Step 3:** Implement `httpx.go`.
- [ ] **Step 4:** `go test ./internal/httpx/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add httpx error and JSON helpers`.

---

### Task 2: Database open + goose migrations

**Files:**

- Create: `src/server-go/internal/db/db.go`, `migrate.go`, `legacy.go`, `db_test.go`, `src/server-go/internal/db/migrations/00001_baseline.sql`
- Spec: the end state of `src/server/db/migrations/*/migration.sql` (read them in order; later files rename, rebuild and alter earlier tables)

**Interfaces:**

- Produces:
  - `func Open(ctx context.Context, path string) (*sql.DB, error)` — opens with the Global Constraints pragmas and pool size, then runs `Migrate`. `path == ":memory:"` gives an in-memory DB.
  - `func PathFor(addonDir string) string` → `<addonDir>/config/sna.db`, creating the dir.
  - `func Migrate(ctx context.Context, db *sql.DB) error` — runs `checkLegacyDrizzle`, then goose `Up`.
  - `var drizzleMigrations = []string{…}` in `legacy.go`: the 9 Drizzle folder names, in order.
  - `func checkLegacyDrizzle(ctx context.Context, db *sql.DB) error`

Behaviour:

- goose v3 Provider API (`goose.NewProvider(goose.DialectSQLite3, db, fsys)`) over `//go:embed migrations/*.sql`. Default version table `goose_db_version`. Never touch `__drizzle_migrations`.
- `00001_baseline.sql` creates the schema the 9 Drizzle migrations end at: tables `configuration`, `users`, `sessions`, `torrents`, `users_torrents`, `torbox_torrents` and index `users_username_unique`, with the same columns, types, `NOT NULL`, defaults, primary keys and foreign keys (incl. `ON DELETE CASCADE`). Every statement uses `IF NOT EXISTS`, so on a database the TS server already migrated it changes nothing. There is no `users.token` unique index (no Drizzle migration creates one, even though `schema.ts` declares it). The `-- +goose Down` section is empty: the baseline cannot be rolled back.
- `checkLegacyDrizzle`: if `__drizzle_migrations` does not exist, return nil. If it has no `name` column, or any name in `drizzleMigrations` is missing from it, return an error that contains `update to the latest TypeScript server version, start it once, then start this server again`.

- [ ] **Step 1: Write failing tests** in `db_test.go`:
  - `TestDrizzleMigrationListMatchesTSServer`: the folder names under `../../../server/db/migrations` equal `drizzleMigrations` (fails when `main` adds a TS migration that has not been ported).
  - `TestMigrateFreshDB`: `Open(ctx, ":memory:")`; the six tables exist; `device_tokens` and `__drizzle_migrations` do not; goose reports version 1.
  - `TestMigrateIsIdempotent`: `Migrate` twice → still version 1, no error.
  - `TestForeignKeysOn`: `PRAGMA foreign_keys` returns 1.
  - `TestLegacyDrizzleComplete`: create `__drizzle_migrations (id INTEGER PRIMARY KEY, hash text NOT NULL, created_at numeric, name text, applied_at TEXT)` holding all 9 names → `Migrate` succeeds and the Drizzle table still has exactly those 9 rows.
  - `TestLegacyDrizzleIncomplete`: same with the last name missing → error contains `update to the latest TypeScript server version`, and `goose_db_version` does not exist.
  - `TestLegacyDrizzleNoNameColumn`: table without `name` → same error.
- [ ] **Step 2:** `go test ./internal/db/` → FAIL.
- [ ] **Step 3:** Implement. Add `github.com/pressly/goose/v3` and `modernc.org/sqlite`.
- [ ] **Step 4:** `go test ./internal/db/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): open SQLite and run goose migrations`.

---

### Task 3: Fixture database created by the TS stack

**Files:**

- Create: `src/server-go/internal/db/testdata/gen-drizzle-fixture.mts`, `src/server-go/internal/db/testdata/drizzle.db`, `src/server-go/internal/db/testdata/README.md`
- Modify: `src/server-go/internal/db/db_test.go`

**Interfaces:**

- Produces: the fixture file `internal/db/testdata/drizzle.db` and these known values, used by Tasks 4, 5, 7:
  - user `admin` / password `admin-pass`, role `admin`, language `hu`, resolutions `["720P","1080P"]`, API token `adminapitoken0000000000000000000`
  - user `alice` / password `alice-pass`, role `user`, language `en`, resolutions `["2160P"]`, API token `aliceapitoken0000000000000000000`
  - a session for `alice` created from token `alicesessiontoken000000000000000`, expiring `2099-01-01T00:00:00Z`
  - configuration row: `localIp` `192.168.1.10`, `remoteUrl` NULL, `deleteAfterHitnrun` true, cron `0 3 * * *`, `downloadTarget` `local`, `torboxApiKey` NULL

The script uses the **real TS stack** so the schema and encodings come from Drizzle, not from us: `better-sqlite3` + `drizzle-orm/better-sqlite3` `migrate()` with `src/server/db/migrations`, the tables from `src/server/db/schema.ts`, `bcryptjs.hashSync(pw, 10)`, and the TS `createSession` logic (SHA-256 hex id). Write rows through Drizzle's query builder (not raw SQL), with `token_rotated_at: new Date()`. It writes to the path given as its first argument. Extension `.mts` keeps it out of the root `tsc`/lint globs. Run it from the repo root with `node --import tsx/esm src/server-go/internal/db/testdata/gen-drizzle-fixture.mts src/server-go/internal/db/testdata/drizzle.db`. If importing `schema.ts` fails on the `@server/*` path aliases, define the six tables inline in the script with the same Drizzle column definitions.

- [ ] **Step 1: Write failing tests** in `db_test.go`:
  - `TestBaselineMatchesDrizzleSchema`: for each of the six tables, compare `PRAGMA table_info`, `PRAGMA index_list` (+ `index_info` per index, ignoring auto-index names) and `PRAGMA foreign_key_list` between a temp copy of the fixture (read before `Migrate`, opened with plain `sql.Open`) and a fresh `Open(ctx, ":memory:")`. Default values are compared as SQL text; normalise only quoting and case.
  - `TestFixtureAdopted`: `Open` a temp copy of the fixture → no error, goose version 1, `__drizzle_migrations` still has 9 rows, `SELECT count(*) FROM users` = 2.
- [ ] **Step 2:** `go test ./internal/db/ -run 'Fixture|Baseline'` → FAIL (fixture missing).
- [ ] **Step 3:** Write the script and `testdata/README.md` (what it contains, the regenerate command), then run it. If `TestBaselineMatchesDrizzleSchema` fails, fix `00001_baseline.sql`, never the fixture.
- [ ] **Step 4:** `go test ./internal/db/` → PASS.
- [ ] **Step 5: Commit** `test(server-go): add Drizzle-created fixture database`.

---

### Task 4: User model, store, passwords and tokens

**Files:**

- Create: `src/server-go/internal/user/user.go`, `store.go`, `password.go`, `token.go`, `user_test.go`
- Spec: `src/server/types/user.ts`, `src/server/app/user/user.utils.ts`, `user.constants.ts`, `schemas/user.schema.ts`

**Interfaces:**

- Consumes: `db.Open`, fixture values from Task 3.
- Produces:
  - `type Role string` (`RoleAdmin`, `RoleUser`), `type Language string` (`LanguageEN`, `LanguageHU`), `type Resolution string` (`R480P` … `R2160P`); `func (r Role) Valid() bool`, same for `Language`, `Resolution`. `var Resolutions = []Resolution{…}` in the order above.
  - `type User struct { ID int64 \`json:"id"\`; Username string \`json:"username"\`; Role Role \`json:"role"\`; PreferredLanguage Language \`json:"preferredLanguage"\`; PreferredResolutions []Resolution \`json:"preferredResolutions"\`; Token string \`json:"token"\` }` — this exact JSON is the API's user shape.
  - ``type Profile struct { Username string `json:"username"`; PreferredLanguage Language `json:"preferredLanguage"`; PreferredResolutions []Resolution `json:"preferredResolutions"` }`` with `func (p Profile) Validate() error` returning `*httpx.Error` 400 with the TS messages: `Username is required`, `Preferred language is required`, `At least one resolution is required`, and `Invalid resolution "<v>"` for unknown values.
  - ``type NewUser struct { Profile; Password string `json:"password"` }``, `Validate()` adds `Password is required`.
  - `type Querier interface { ExecContext(…); QueryContext(…); QueryRowContext(…) }` (satisfied by `*sql.DB` and `*sql.Tx`).
  - `type Store struct{ DB *sql.DB }` with:
    - `ByID(ctx, id int64) (*User, error)`, `ByUsername(ctx, name string) (*User, error)`, `ByToken(ctx, token string) (*User, error)` — return `nil, nil` when not found.
    - `List(ctx) ([]User, error)` ordered by `id`.
    - `Authenticate(ctx, username, password string) (*User, error)` — `nil, nil` on unknown user or wrong password.
    - `Create(ctx, q Querier, u NewUser, role Role) (*User, error)` — generates the token, hashes the password, sets `token_rotated_at` = now (seconds). Takes a `Querier` so config setup can call it inside its transaction.
    - `UpdateProfile(ctx, id int64, p Profile) (*User, error)` — also sets `token_rotated_at` = now (TS does).
    - `UpdatePassword(ctx, id int64, password string) error`
    - `RotateToken(ctx, id int64) (string, error)` — new token, `token_rotated_at` = now.
    - `Delete(ctx, id int64) error`
  - `func HashPassword(pw string) (string, error)` (cost 10), `func CheckPassword(hash, pw string) bool`.
  - `func NewToken() string` (Global Constraints format).

- [ ] **Step 1: Write failing tests** in `user_test.go`:
  - `TestFixtureUsersDecode`: open a temp copy of the fixture; `ByUsername("admin")` returns role `admin`, language `hu`, resolutions `[720P 1080P]`, token `adminapitoken0000000000000000000`.
  - `TestAuthenticateBcryptjsHash`: `Authenticate("alice","alice-pass")` returns alice; wrong password and unknown user return `nil, nil`.
  - `TestByToken`: fixture `aliceapitoken0000000000000000000` → alice; `"nope"` → nil.
  - `TestCreateRoundTrip`: in-memory DB, `Create` a user, re-read with `ByID`, fields equal; raw `SELECT preferred_resolutions` is exactly `["480P","720P"]` for input `[480P 720P]`; raw `token_rotated_at` is within 5 of `time.Now().Unix()`.
  - `TestNewTokenFormat`: 32 chars, matches `^[a-z2-7]{32}$`, two calls differ.
  - `TestUserJSON`: `json.Marshal` of a `User` yields keys exactly `id, username, role, preferredLanguage, preferredResolutions, token`.
  - `TestProfileValidate`: empty username, language `de`, empty resolutions, resolution `999P` each return a 400 `*httpx.Error` with the messages above.
- [ ] **Step 2:** `go test ./internal/user/` → FAIL.
- [ ] **Step 3:** Implement; add `golang.org/x/crypto`.
- [ ] **Step 4:** `go test ./internal/user/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add user model and store`.

---

### Task 5: Sessions, auth middleware, login and logout

**Files:**

- Create: `src/server-go/internal/auth/session.go`, `middleware.go`, `handlers.go`, `auth_test.go`
- Spec: `src/server/app/auth/*.ts`

**Interfaces:**

- Consumes: `user.Store`, `user.User`, `httpx`.
- Produces:
  - `type Session struct { ID string; UserID int64; ExpiresAt time.Time }`
  - `type Sessions struct { DB *sql.DB; Now func() time.Time }` (`Now` nil → `time.Now`) with `Create(ctx, token string, userID int64) (Session, error)`, `Validate(ctx, token string) (*Session, *user.User, error)` (nil, nil, nil when missing or expired; deletes expired rows; extends per Global Constraints), `Invalidate(ctx, id string) error`.
  - `type Allow int` with `AnyUser`, `AdminOnly`, `AdminOrSelf`.
  - `type Auth struct { Users *user.Store; Sessions *Sessions }`
  - `func (a *Auth) RequireSession(allow Allow) func(http.Handler) http.Handler` — reads cookie `session`; missing/invalid → 401 empty body; not allowed → 403 empty body. `AdminOrSelf` compares against chi URL param `userId`.
  - `func (a *Auth) RequireURLToken(adminOnly bool) func(http.Handler) http.Handler` — chi URL param `token`; unknown → 401; non-admin with `adminOnly` → 403.
  - `func UserFrom(ctx context.Context) *user.User`, `func SessionFrom(ctx context.Context) *Session`.
  - `func (a *Auth) Routes(r chi.Router)` — registers `POST /login` and `POST /logout` (mounted under `/api` by the caller).
  - Login: body `{"username","password"}` (both strings, may be empty); bad credentials → 401 text `Incorrect credentials`; success → 200 empty body + cookie. Logout (requires session): deletes the session, clears the cookie (`Max-Age=0`, `Path=/`), 204.

- [ ] **Step 1: Write failing tests** in `auth_test.go` (use `httptest` and a chi router with `a.Routes` under `/api`):
  - `TestLoginSetsCookie`: fixture admin login → 200, cookie `session` with `HttpOnly`, `SameSite=Strict`, `Path=/`, expiry ~20 days ahead; the `sessions` row id equals hex SHA-256 of the cookie value and `expires_at` is in milliseconds (> 1e12).
  - `TestLoginWrongPassword`: 401, body `Incorrect credentials`.
  - `TestFixtureSessionAuthenticates`: request with cookie `session=alicesessiontoken000000000000000` through `RequireSession(AnyUser)` → handler sees alice.
  - `TestExpiredSessionDeleted`: session with `ExpiresAt` in the past → 401 and the row is gone.
  - `TestSessionRefresh`: `Now` set so 5 days remain → `expires_at` moves to now + 20 days; with 15 days remaining → unchanged.
  - `TestAdminOnly` and `TestAdminOrSelf`: alice → 403 on admin-only; alice on `/users/{alice.id}` → allowed, on admin's id → 403; admin → allowed on both.
  - `TestRequireURLToken`: fixture alice API token → allowed; `bogus` → 401; `adminOnly` with alice → 403.
  - `TestLogout`: 204, row deleted, `Set-Cookie` has `Max-Age=0`.
  - `TestConcurrentLogins`: 20 parallel logins all return 200 (guards against `SQLITE_BUSY`).
- [ ] **Step 2:** `go test ./internal/auth/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/auth/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add sessions, auth middleware and login/logout`.

---

### Task 6: User API

**Files:**

- Create: `src/server-go/internal/userapi/userapi.go`, `userapi_test.go`
- Spec: `src/server/app/user/user.routes.ts`, `user.middleware.ts`

**Interfaces:**

- Consumes: `auth.Auth` (middleware, `UserFrom`), `user.Store`, `user.Profile`, `user.NewUser`, `httpx`.
- Produces: `func Routes(a *auth.Auth, users *user.Store) func(chi.Router)` — mounted at `/api/users`.

Routes (status and body must match exactly):

| Route                              | Guard         | Behaviour                                                                                                                                                |
| ---------------------------------- | ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `GET /api/users`                   | admin         | 200 `[]User`                                                                                                                                             |
| `GET /api/users/me`                | any session   | 200 `User`                                                                                                                                               |
| `POST /api/users`                  | admin         | validate `NewUser` (400 text); existing username → 400 JSON `{"success":false,"message":"Username is already taken."}`; else 201 `User` with role `user` |
| `PUT /api/users/{userId}`          | admin or self | validate `Profile` (400 text) before lookup; unknown id → 404 JSON `{"message":"User not found"}`; 200 updated `User`                                    |
| `PUT /api/users/{userId}/password` | admin or self | body `{"password"}` non-empty else 400 `Password is required`; 404 as above; 200 `{"message":"Password updated successfully"}`                           |
| `PUT /api/users/{userId}/token`    | admin or self | 404 as above; 200 `{"apiToken":"<new>"}`                                                                                                                 |
| `DELETE /api/users/{userId}`       | admin         | 404 as above; admin target → 400 JSON `{"message":"Cannot delete an admin user."}`; 200 `{"message":"User deleted successfully"}`                        |

- [ ] **Step 1: Write failing tests** in `userapi_test.go`, one per table row (happy path plus each listed error), plus:
  - `TestDeleteUserCascadesSessions`: create a session for alice, delete alice → `SELECT count(*) FROM sessions WHERE user_id = ?` is 0.
  - `TestBadBodies`: `POST /api/users` with malformed JSON, `preferredLanguage: "de"`, `preferredResolutions: []` → each 400, never 500.
  - `TestNonNumericUserID`: `PUT /api/users/abc` as admin → 404 JSON `{"message":"User not found"}`.
- [ ] **Step 2:** `go test ./internal/userapi/` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** `go test ./internal/userapi/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add user API routes`.

---

### Task 7: TorBox key validation + config API

**Files:**

- Create: `src/server-go/internal/torbox/torbox.go`, `torbox_test.go`, `src/server-go/internal/config/config.go`, `store.go`, `handlers.go`, `config_test.go`
- Spec: `src/server/app/config/*.ts`, `src/server/schemas/config.schema.ts`, `src/server/utils/https.ts`, `src/server/app/torbox/torbox.service.ts` (`validateKey`, `request`)

**Interfaces:**

- Consumes: `user.Store.Create` with a `*sql.Tx`, `auth.Auth`, `httpx`.
- Produces:
  - `torbox.Client{ BaseURL string; HTTP *http.Client }` with `ValidateKey(ctx, key string) (bool, error)`: `GET {BaseURL}/v1/api/user/me` with `Authorization: Bearer <key>`, 10 s timeout. `success: true` → true; status 401 or `error` in `BAD_TOKEN`, `NO_AUTH` → false; anything else (network error, 5xx) → `*httpx.Error` 502 `Could not reach TorBox to verify the API key.`
  - `type KeyValidator interface { ValidateKey(ctx context.Context, key string) (bool, error) }`
  - `config.Config` JSON: `id, localIp, remoteUrl (string|null), deleteAfterHitnrun (bool), deleteAfterHitnrunCron, downloadTarget, localUrl, hasTorboxApiKey`. The TorBox key itself is never serialised.
  - `func LocalURL(ip string, httpsPort int, hostname string) string` — `https://<ip with . replaced by ->.<hostname>` plus `:<port>` unless port is 443.
  - `config.Store{ DB *sql.DB; Users *user.Store; HTTPSPort int; LocalIPHostname string }` with `Get(ctx) (*Config, error)` (nil when no row), `TorboxAPIKey(ctx) (string, error)` ("" when none), `Setup(ctx, req SetupRequest) error` (config row + admin user in one transaction), `Update(ctx, req UpdateRequest) (*Config, error)` (row id 1; empty `torboxApiKey` keeps the stored key).
  - Request types matching `config.schema.ts`: `UpdateRequest{ LocalIP; RemoteURL; DeleteAfterHitnrun{Enabled bool; Cron string}; DownloadTarget; TorboxAPIKey }`, `SetupRequest{ UpdateRequest; Admin user.NewUser }`; `Validate()` → 400 text: invalid IPv4 `Invalid IPv4 address`, `remoteUrl` neither empty nor an absolute http(s) URL `Invalid URL`, enabled with bad cron (robfig `cron.ParseStandard`) `Invalid cron expression`, bad target, and for setup only `TorBox API key is required.` when target is `torbox` with an empty key. `TorboxAPIKey` is trimmed.
  - `func Routes(a *auth.Auth, s *Store, kv KeyValidator, onChange func(*Config)) func(chi.Router)` — `onChange` may be nil (the cleanup scheduler hooks in here in Phase 3).

Routes:

| Route                           | Guard       | Behaviour                                                                                                                                                                                                                                                                                  |
| ------------------------------- | ----------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `GET /api/config/is-configured` | none        | 200 `{"isConfigured":bool}`                                                                                                                                                                                                                                                                |
| `GET /api/config`               | any session | no config → 404 empty; else 200 `Config`                                                                                                                                                                                                                                                   |
| `POST /api/config`              | none        | config exists → 400 text `Config already exists.`; validate; admin username taken → 400 text `Username is already taken.`; torbox target → key check (missing 400 `TorBox API key is required.`, invalid 400 `Invalid TorBox API key.`); 201 `{"message":"Setup completed successfully."}` |
| `PUT /api/config`               | admin       | no config → 404 text `Addon configuration is missing.`; validate; torbox key check using request key or stored key; 200 updated `Config`                                                                                                                                                   |

`GET /api/config/issues` is out of scope (needs nCore, Phase 2).

- [ ] **Step 1: Write failing tests**: `torbox_test.go` with `httptest.Server` covering success, 401, `BAD_TOKEN`, 500 → 502 error. `config_test.go`:
  - `TestFixtureConfig`: fixture `GET /api/config` (alice session) → `localUrl` `https://192-168-1-10.local-ip.medicmobile.org:3443`, `deleteAfterHitnrun` true, `remoteUrl` null, `hasTorboxApiKey` false, no `torboxApiKey` key in the JSON.
  - `TestLocalURLPort443`: no `:443` suffix.
  - `TestSetupFlow`: empty DB → `is-configured` false; `POST` → 201; `is-configured` true; the admin can log in; second `POST` → 400 `Config already exists.`
  - `TestSetupValidation`: bad IP, bad URL, enabled with cron `not a cron`, `torbox` without key → each 400 with the messages above; disabled with an invalid cron → accepted (TS only checks when enabled).
  - `TestUpdateKeepsTorboxKey`: stored key `k1`; `PUT` with `torboxApiKey: ""` and target `torbox` → validator called with `k1`, stored key still `k1`, `hasTorboxApiKey` true.
  - `TestUpdateInvalidKey`: fake validator returns false → 400 `Invalid TorBox API key.`; returns a 502 error → 502.
  - `TestUpdateRequiresAdmin`: alice → 403.
  - `TestOnChangeCalled`: setup and update both call `onChange` with the new config.
- [ ] **Step 2:** `go test ./internal/torbox/ ./internal/config/` → FAIL.
- [ ] **Step 3:** Implement; add `github.com/robfig/cron/v3`.
- [ ] **Step 4:** `go test ./internal/torbox/ ./internal/config/` → PASS.
- [ ] **Step 5: Commit** `feat(server-go): add config API and TorBox key validation`.

---

### Task 8: Wire it up, logging, CI

**Files:**

- Create: `src/server-go/internal/logging/logging.go`, `logging_test.go`
- Modify: `src/server-go/internal/env/env.go`, `env_test.go`, `src/server-go/main.go`, `router.go`, `router_test.go`, `src/server-go/README.md`, `.github/workflows/ci.yml`

**Interfaces:**

- Consumes: everything above.
- Produces:
  - `func logging.New(level string, w io.Writer) *slog.Logger` — text handler; `warn` → `slog.LevelWarn`, `fatal` → `slog.LevelError + 4`.
  - `type Deps struct { Auth *auth.Auth; Users *user.Store; Config *config.Store; Torbox config.KeyValidator }` and `func newRouter(d Deps) http.Handler` — CORS (Global Constraints), `Recoverer`, `/api/health`, `/api` + `auth.Routes`, `/api/users` + `userapi.Routes`, `/api` + `config.Routes(…, nil)`.

- [ ] **Step 1: Write failing tests:**
  - `env_test.go` `TestLogLevels`: `LOG_LEVEL=warn` loads; `LOG_LEVEL=warning` and `trace` fail.
  - `logging_test.go`: level `warn` drops `Info`, keeps `Warn`.
  - `router_test.go`: build `Deps` on an in-memory DB; `OPTIONS /api/users/me` with `Origin` and `Access-Control-Request-Method: GET` → `Access-Control-Allow-Origin: *`; `GET /api/config/is-configured` → 200 `{"isConfigured":false}`; existing health and 404 tests still pass.
- [ ] **Step 2:** `go test ./...` → FAIL.
- [ ] **Step 3:** Implement. Fix `logLevels` in `env.go` to `debug, info, warn, error, fatal`. `main.go`: `env.LoadFromOS` → `logging.New` → `slog.SetDefault` → `db.Open(ctx, db.PathFor(cfg.AddonDir))` → build `Deps` (`torbox.Client{BaseURL: cfg.TorboxAPIURL}`) → serve HTTP; close the DB after shutdown. HTTPS stays out until Phase 3. Add `github.com/go-chi/cors`. Update the README layout. In `ci.yml`, add `go-rewrite` to the push and pull_request branch lists and a `server-go` job: `actions/checkout@v4`, `actions/setup-go@v5` with `go-version-file: src/server-go/go.mod`, then in `working-directory: src/server-go`: `test -z "$(gofmt -l .)"`, `go vet ./...`, `go test -race ./...`.
- [ ] **Step 4:** `go test ./...` → PASS; `gofmt -l .` prints nothing; `go vet ./...` clean. Manual check: `ADDON_DIR=$(mktemp -d) NCORE_USERNAME=u NCORE_PASSWORD=p PORT=39123 go run .` then `curl -s localhost:39123/api/config/is-configured` → `{"isConfigured":false}`.
- [ ] **Step 5: Commit** `feat(server-go): wire database, auth, user and config routes`.
