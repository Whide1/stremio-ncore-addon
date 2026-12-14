# Go Phase 4 (Cutover) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the Go server ready to replace the TypeScript server: the React client types its API calls from an OpenAPI contract instead of `@server/exports`, the Go binary serves the built frontend itself, and one Go-only Docker image runs the whole addon.

**Architecture:** A hand-written OpenAPI 3.1.1 file (`src/server-go/openapi.yaml`) is the contract. Go contract tests drive the real router through a validator, so the Go server cannot drift from it. `openapi-typescript` generates the client's types from the same file, and `openapi-fetch` replaces the Hono RPC client. Vite builds the client into `src/server-go/internal/web/dist`, which the binary embeds with `embed.FS` and serves with an SPA fallback. A three-stage Dockerfile (Node builds the client, Go builds the binary, distroless runs it) replaces the Node image for the Go server.

**Tech Stack:** Go 1.27.5, chi v5, `github.com/getkin/kin-openapi` (tests only), `openapi-typescript`, `openapi-fetch`, Vite 8, distroless `static-debian13:nonroot`.

**Spec:** the "Go server rewrite plan" Claude Doc (https://claude.ai/artifact/VYdYZE2AQtSawiBCAXJzax), roadmap phase "4 · Cutover": "Client on generated OpenAPI types, frontend served with embed.FS, Go-only Dockerfile", gated by "Contract tests pass and a week of daily use, then retire src/server and merge to main". This plan settles the doc's open question "huma (code-first) or a hand-written spec": hand-written spec, because the chi handlers already exist and huma would mean rewriting every one of them.

**Out of scope (gated):** deleting `src/server`, switching the root `Dockerfile`/`compose.yaml`/`release` script to Go, dropping TS-only dependencies, and merging to `main`. Those happen in a separate retirement PR only after the Phase 3 manual Stremio gate, the nCore announce check, and a week of daily use on the Go image, each with the user's go-ahead.

## Global Constraints

- Do not modify anything under `src/server/`. The TS server must keep building, passing its tests, and serving the client until retirement.
- The client's visible behaviour must not change: same requests, same error messages shown, same pages.
- After Task 3, nothing in `src/client` imports from `@server/*` (enforced by lint).
- Never hand-edit generated files: `src/client/integrations/api/schema.gen.ts` comes only from `pnpm api:types`, `routeTree.gen.ts` only from the router plugin, golden files only from their generators.
- Go 1.27.5, chi v5, `log/slog`; Go module root is `src/server-go`; `main.go` stays at its root (no `cmd/`).
- Docker image: `gcr.io/distroless/static-debian13:nonroot`, user `nonroot` (uid 65532), `ADDON_DIR=/addon`, ports `3000 3443 6881/tcp 6881/udp`.
- Never log or return the nCore password or cookies, download passkeys, user API tokens (other than the existing token endpoints and `User.token`), or the TorBox API key.
- Node is at `~/.nvm/versions/node/v24.24.0/bin/node`; run pnpm scripts from the repo root.
- No real nCore downloads or announces, no TorBox account changes, no `docker volume prune` / `docker system prune`; remove only containers and volumes this plan creates (`docker rm -f -v <name>`, `docker volume rm <name>`).
- Each task ends with `gofmt -l .` empty, `go vet ./...` and `go test -race ./...` passing in `src/server-go`, and `pnpm fmt:check`, `pnpm lint:check`, `pnpm typecheck`, `pnpm test` passing at the root.

## Review Focus

1. **Existing installs:** a volume written by the TS image (root-owned files) mounted into the nonroot Go image. Expect a startup error that names the directory, uid 65532 and the fix, not a crash deep in SQLite or the torrent engine. Test in Task 5.
2. **Secrets in JSON:** `GET /api/config` and the user endpoints must not grow fields like a password hash, nCore password, or the TorBox key. Response schemas use `additionalProperties: false`, so an extra field fails the contract test. Test in Task 1.
3. **Deep links and upgrades:** reloading `/settings` or `/torrents` serves `index.html`, while a missing `/assets/*.js` returns 404 (an HTML 200 there breaks module loading after an upgrade). `index.html` is `no-cache`. Tests in Task 4.
4. **Server error text:** a 400/401/409 still shows the server's message in the UI exactly as before (for example a duplicate username). Test in Task 3.
5. **Route precedence:** the SPA fallback must not swallow `/manifest.json`, `/api/auth/{token}/manifest.json`, stream and play routes, `/torbox-downloading.mp4`, or unknown `/api/*` paths (those stay JSON 404). Test in Task 4.

## Stack

GitHub stacked PRs on `go-rewrite` via gh-stack: `phase4/1-openapi` (Task 1), `phase4/2-client` (Tasks 2–3), `phase4/3-embed` (Task 4), `phase4/4-docker` (Task 5).

---

### Task 1: OpenAPI contract and Go contract tests

**Files:**

- Create: `src/server-go/openapi.yaml`
- Create: `src/server-go/contract_test.go`
- Modify: `src/server-go/go.mod`, `go.sum` (add `github.com/getkin/kin-openapi`, used only in tests)

**Interfaces:**

- Produces: `openapi.yaml`, declaring `openapi: 3.1.1`, with these 17 operations and `operationId`s, which later tasks generate types from:

| Method | Path                           | operationId                 |
| ------ | ------------------------------ | --------------------------- |
| GET    | `/api/config/is-configured`    | `getIsConfigured`           |
| GET    | `/api/config`                  | `getConfig`                 |
| POST   | `/api/config`                  | `createConfig`              |
| PUT    | `/api/config`                  | `updateConfig`              |
| POST   | `/api/login`                   | `login`                     |
| POST   | `/api/logout`                  | `logout`                    |
| GET    | `/api/users`                   | `listUsers`                 |
| POST   | `/api/users`                   | `createUser`                |
| GET    | `/api/users/me`                | `getMe`                     |
| PUT    | `/api/users/{userId}`          | `updateUser`                |
| DELETE | `/api/users/{userId}`          | `deleteUser`                |
| PUT    | `/api/users/{userId}/password` | `updatePassword`            |
| PUT    | `/api/users/{userId}/token`    | `regenerateToken`           |
| GET    | `/api/torrents`                | `listTorrents`              |
| DELETE | `/api/torrents/{infoHash}`     | `deleteTorrent`             |
| GET    | `/api/torrents/unnecessary`    | `listUnnecessaryTorrents`   |
| DELETE | `/api/torrents/unnecessary`    | `deleteUnnecessaryTorrents` |

- Component schemas, named so the client can alias them: `User`, `UserRole`, `Language`, `Resolution`, `DownloadTarget`, `Configuration`, `CreateConfigRequest`, `UpdateConfigRequest`, `CreateUserRequest`, `UpdateUserRequest`, `UpdatePasswordRequest`, `LoginCredentials`, `TorrentSummary`, `TorrentFileSummary`, `DeleteUnnecessaryTorrentsResponse`, `Error`.
- Stremio-facing routes (manifest, stream list, play) and the config issues route are not in the spec: the client does not call them, and Phase 2/3 golden and compare tests cover them.

- [ ] **Step 1: Write `openapi.yaml`**

Derive each shape from the Go handler and its JSON tags (`internal/user`, `internal/userapi`, `internal/config`, `internal/playback/admin.go`, `internal/httpx`), cross-checked against the TS types the client uses today (`src/server/exports.ts`). Rules: every object schema sets `additionalProperties: false` and lists `required`; enums are exact (`UserRole`: `admin`, `user`; `Language`: `en`, `hu`; `Resolution`: the six values of `resolutionValues` in `src/server/app/user/user.constants.ts`; `DownloadTarget`: `local`, `torbox`); nullable fields use `type: [X, "null"]`; authenticated operations declare the session cookie security scheme; each operation lists the error statuses its handler can return with the `Error` schema.

- [ ] **Step 2: Write the failing contract tests in `contract_test.go`**

Reuse the fixture router helpers in `router_test.go`. Wrap the router in a test-only handler that validates every request and response with `openapi3filter` (route lookup via `routers/gorillamux` or `routers/legacy`), and fails the test on any validation error and on any request whose route is not in the spec under `/api/` (except paths the spec deliberately leaves out).

```go
func TestContractScenario(t *testing.T)
// setup (createConfig) → getIsConfigured → login → getMe → getConfig → updateConfig
// → createUser → listUsers → updateUser → updatePassword → regenerateToken → deleteUser
// → listTorrents → listUnnecessaryTorrents → deleteUnnecessaryTorrents → deleteTorrent
// → logout. Every request and response validates against openapi.yaml.

func TestContractErrors(t *testing.T)
// login with a wrong password (401), createUser with a duplicate username,
// createConfig with an invalid body (400), getMe without a session (401):
// each response validates and matches the Error schema.

func TestContractCoversEveryOperation(t *testing.T)
// After the scenario and error tests' requests, every operationId in
// openapi.yaml was hit at least once with a 2xx response.

func TestContractRejectsExtraFields(t *testing.T)
// A response with one extra property (e.g. getMe plus "passwordHash")
// fails validation: proves additionalProperties: false is enforced.
```

- [ ] **Step 3: Run to verify they fail**

Run (in `src/server-go`): `go test -run Contract -race .`
Expected: FAIL until the spec and the wrapper agree with the handlers.

- [ ] **Step 4: Fix the spec until the tests pass**

Change `openapi.yaml`, never a handler, unless a handler differs from the TS server. In that case stop and report: that's a parity bug, and its fix gets its own commit with a test.

- [ ] **Step 5: Run all checks** (Global Constraints list) and confirm PASS.

- [ ] **Step 6: Commit**

```bash
git add src/server-go/openapi.yaml src/server-go/contract_test.go src/server-go/go.mod src/server-go/go.sum
git commit -m "feat(server-go): OpenAPI contract for the client API, checked by contract tests"
```

---

### Task 2: Move shared values from the TS server into the client

**Files:**

- Create: `src/client/shared/user.ts`: `UserRole`, `Language`, `Resolution` (const objects + types, same values as today), `languageValues`, `resolutionValues`
- Create: `src/client/shared/config.ts`: `downloadTargetValues`, `DownloadTarget`
- Create: `src/client/shared/schemas/config.ts`, `login.ts`, `user.ts`: the zod schemas and inferred types from `src/server/schemas/`, unchanged in behaviour
- Create: `src/client/shared/format-bytes.ts`: `formatBytes`
- Create: `src/client/shared/schemas/schemas.test.ts`, `src/client/shared/format-bytes.test.ts`
- Modify: every `src/client` file that imports a value (not only a type) from `@server/exports`

**Interfaces:**

- Produces: `@client/shared/user`, `@client/shared/config`, `@client/shared/schemas/{config,login,user}`, `@client/shared/format-bytes`, with the same export names `@server/exports` used.
- `Resolution` becomes a client const object with the same string values as `@ctrl/video-filename-parser`'s enum for the six resolutions, so the client no longer needs that library.

- [ ] **Step 1: Write failing tests**

`schemas.test.ts`: `createConfigSchema` rejects `downloadTarget: 'torbox'` with an empty `torboxApiKey` (path `torboxApiKey`, message `TorBox API key is required.`); rejects `deleteAfterHitnrun: {enabled: true, cron: 'nope'}` (path `deleteAfterHitnrun.cron`, message `Invalid cron expression`); accepts `{enabled: false, cron: 'nope'}`. `updateConfigSchema` accepts an empty `torboxApiKey` with `torbox`. `createUserSchema` gives `Username is required`, `Password is required`, `At least one resolution is required`. `formatBytes` matches the TS output for 0, 1023, 1024, 1536 and 5 GiB (copy the expected strings from running the TS function).

- [ ] **Step 2: Run to verify they fail** (`pnpm test src/client/shared`): FAIL, modules missing.

- [ ] **Step 3: Create the modules and switch the value imports**

Type-only imports from `@server/exports` (`User`, `Configuration`, `Torrent*`, `DeleteUnnecessaryTorrentsResponse`) stay until Task 3.

- [ ] **Step 4: Run all checks** and confirm PASS.

- [ ] **Step 5: Commit**: `refactor(client): own the enums, form schemas and formatBytes`

---

### Task 3: Generated API types and the openapi-fetch client

**Files:**

- Modify: `package.json`: add `openapi-fetch` and `openapi-typescript` to `devDependencies` (the repo keeps client libraries there); add script `"api:types": "openapi-typescript src/server-go/openapi.yaml -o src/client/integrations/api/schema.gen.ts"`
- Create: `src/client/integrations/api/schema.gen.ts` (generated)
- Create: `src/client/integrations/api/types.ts`: `export type User = components['schemas']['User']`, and the same for `Configuration`, `TorrentSummary`, `TorrentFileSummary`, `DeleteUnnecessaryTorrentsResponse`; plus type-level equality checks of `UserRole`, `Language`, `Resolution`, `DownloadTarget` from `@client/shared` against the generated enums (a mismatch fails `pnpm typecheck`)
- Modify: `src/client/integrations/api/index.ts`, the 16 files that call `apiClient`, `queries.test.ts`, remaining `@server/exports` type imports
- Create: `src/client/integrations/api/api.test.ts`
- Modify: `oxlint.config.ts`: `no-restricted-imports` forbids `@server/*` under `src/client/**`
- Modify: `.github/workflows/ci.yml`: in the `ci` job, after install, `pnpm api:types && git diff --exit-code src/client/integrations/api/schema.gen.ts`

**Interfaces:**

- Consumes: `openapi.yaml` (Task 1); `@client/shared/*` (Task 2).
- Produces, in `src/client/integrations/api/index.ts`:
  - `export const api = createClient<paths>({ baseUrl: window.location.origin, fetch: (request) => globalThis.fetch(request) })`. The wrapper lets tests stub `fetch` after import.
  - `export function unwrap<T>(result: { data?: T; error?: unknown; response: Response }): T`. It returns `data`, or `undefined` as `T` for empty 2xx bodies. On a non-2xx it throws `new Error(message)`, where `message` is the error body as text (a string as-is, anything else `JSON.stringify`-ed), or `HTTP error. Status: <status>` when the body is empty. That's the same text `handleHttpError` shows today.
  - `export function manifestUrl(token: string): string` returns `${window.location.origin}/api/auth/${encodeURIComponent(token)}/manifest.json`, replacing `$url()` in `account.tsx`.
- `handleHttpError` stays only if something still uses it; otherwise delete it.

- [ ] **Step 1: Write failing tests**

`api.test.ts`, with `fetch` stubbed: `unwrap` returns parsed JSON on 200. On 409 with body `{"message":"Username already exists"}` it throws with message `{"message":"Username already exists"}`; check `handleHttpError` against the same body and assert identical text. On a 401 with a plain-text body it throws that text; on a 500 with an empty body, `HTTP error. Status: 500`. `manifestUrl('a/b')` returns `…/api/auth/a%2Fb/manifest.json`. Rewrite `queries.test.ts` to stub `fetch` and assert the request method and path for each query (`GET /api/config`, `GET /api/config/is-configured`, `GET /api/users/me`, `GET /api/users`, `GET /api/torrents`, `GET /api/torrents/unnecessary`), keeping its current assertions on returned values.

- [ ] **Step 2: Run to verify they fail** (`pnpm test src/client/integrations`).

- [ ] **Step 3: Generate types and convert every call site**

Run `pnpm api:types`, then convert each call site to `unwrap(await api.GET('/api/torrents'))` style. Path params use `params: { path: { userId } }`. `me.ts` keeps its abort `signal`. A `credentials` or header option that `hc` set must carry over. Remove `hono/client` from the client.

- [ ] **Step 4: Run all checks** and confirm PASS. Also `grep -rn "@server" src/client` prints nothing.

- [ ] **Step 5: Manual smoke test against both servers**

Run `pnpm build`, then start the TS server (`pnpm preview`) with a scratch `ADDON_DIR` and a scratch DB. Do setup, log in, open settings, create, edit and delete a user, change the config, and try a duplicate username to see its error text. Record the result in the report. The flow never searches nCore. The same flow against the Go server happens in Task 4, once Go serves the client.

- [ ] **Step 6: Commit**: `feat(client): type the API from the OpenAPI contract with openapi-fetch`

---

### Task 4: Serve the embedded frontend from the Go binary

**Files:**

- Create: `vite.client.config.ts` (root). Client-only build: the same React, TanStack Router, babel/React Compiler and Tailwind plugins as `vite.config.ts`, without `fullstack()` and the migrations copy. `root: 'src/client'`, `build.outDir: '../server-go/internal/web/dist'`, `emptyOutDir: true`. Dev server proxies `/api`, `/manifest.json`, `/torbox-downloading.mp4` and `/stremio-ncore-addon-logo-rounded.png` to `http://localhost:3000`.
- Modify: `package.json` scripts: `"build:client": "vite build --config vite.client.config.ts && touch src/server-go/internal/web/dist/.gitkeep"`, `"dev:go": "vite --config vite.client.config.ts"`
- Create: `src/server-go/internal/web/web.go`, `web_test.go`, `dist/.gitkeep`
- Modify: `.gitignore`: `src/server-go/internal/web/dist/*` and `!src/server-go/internal/web/dist/.gitkeep`
- Modify: `src/server-go/router.go`, `router_test.go`, `src/server-go/README.md`

**Interfaces:**

- Produces, in package `web`:
  - `//go:embed all:dist` → `var dist embed.FS`; `func Files() fs.FS` returns the `dist` sub-tree.
  - `func Handler(fsys fs.FS) http.Handler`. GET/HEAD only (other methods 405). Path cleaned with `path.Clean`, and no file outside `fsys` is ever served. Rules:
    - An existing file is served with `http.ServeContent`. `/assets/*` gets `Cache-Control: public, max-age=31536000, immutable`.
    - A missing path under `/assets/` returns 404.
    - Any other path serves `index.html` with `Cache-Control: no-cache` and status 200.
    - If `index.html` is missing (frontend not built), it returns 503 with body `frontend not built: run pnpm build:client`.
- `newRouter` mounts `web.Handler(d.Web)` as the root `NotFound` handler, with a new `Deps.Web fs.FS` (`main.go` passes `web.Files()`). Inside `/api`, `NotFound` stays a JSON 404 (`{"message":"Not Found"}` via `httpx`).

- [ ] **Step 1: Write failing tests**

`web_test.go`, with `fstest.MapFS` holding `index.html`, `assets/app-abc123.js`, `favicon.ico`:

- `/` gives index.html and `no-cache`.
- `/settings` and `/torrents/x` give index.html with 200.
- `/assets/app-abc123.js` gives the JS file with the `immutable` header and a JS content type.
- `/assets/missing.js` gives 404.
- `/favicon.ico` gives the file.
- `/../go.mod` and `/%2e%2e/go.mod` never serve anything outside the FS.
- `POST /settings` gives 405.
- A MapFS without index.html gives 503 with the exact body.

`router_test.go`:

- `TestSPAFallback`: `/settings` gives index.html.
- `TestSPADoesNotShadowRoutes`: `/manifest.json`, `/api/auth/{token}/manifest.json`, `/torbox-downloading.mp4` and `/api/health` keep their own responses, and `/api/nope` stays a JSON 404 (the existing `TestUnknownRouteIs404` keeps passing).

- [ ] **Step 2: Run to verify they fail** (`go test -race ./internal/web/ .`).

- [ ] **Step 3: Implement `web.Handler`, `web.Files`, the router change and the Vite config**

- [ ] **Step 4: Verify the client build**

Run `pnpm build` and `pnpm build:client`. The file list under `src/server-go/internal/web/dist` (ignoring `.gitkeep`) must equal the list under `dist/static`. Then `go build` and run the binary with a scratch `ADDON_DIR`. `curl -i localhost:3000/`, `/settings` and one `/assets/...` file must return the expected headers. Open `/` in a browser through the binary and do setup and login. Record the results in the report.

- [ ] **Step 5: README**: how to build and run the Go server with its frontend (`pnpm build:client && go run .`), how to run dev (`go run .` plus `pnpm dev:go`), and the deliberate difference: unknown `/api/*` GETs return a JSON 404, where the TS server returns index.html.

- [ ] **Step 6: Run all checks** and confirm PASS.

- [ ] **Step 7: Commit**: `feat(server-go): serve the embedded client with an SPA fallback`

---

### Task 5: Go-only Docker image and switching from the TS image

**Files:**

- Modify: `src/server-go/Dockerfile`. Its build context becomes the repo root (`docker build -f src/server-go/Dockerfile .`), in three stages:
  1. `FROM --platform=$BUILDPLATFORM node:26-trixie-slim AS client`: install pnpm, `pnpm install --frozen-lockfile --ignore-scripts`, copy `src/client`, `src/server-go/openapi.yaml`, the Vite and TS configs, then `pnpm build:client`. If `--ignore-scripts` breaks the Vite build, drop the flag and add the TS image's `python3 make g++` line, with a comment saying why.
  2. The existing Go stage: copy `src/server-go`, then copy the client stage's `internal/web/dist` over it, then build.
  3. The existing distroless runtime, unchanged.
- Create: `src/server-go/Dockerfile.dockerignore` (BuildKit reads it for this Dockerfile). It excludes `node_modules`, `dist`, `coverage`, `downloads`, `.env*`, `**/testdata`, `**/*_test.go`, `src/server-go/internal/web/dist/*`.
- Delete: `src/server-go/.dockerignore`
- Create: `compose.go.yaml`. Same service, ports, volumes and `env_file` as `compose.yaml`, but `build: {context: ., dockerfile: src/server-go/Dockerfile}` and `image: stremio-ncore-addon-go:local`.
- Create: `src/server-go/internal/env/writable.go`, `writable_test.go`
- Modify: `src/server-go/main.go`. It calls the check right after loading env and exits 1 with the error logged.
- Modify: `src/server-go/README.md`, `.github/workflows/ci.yml`

**Interfaces:**

- Produces: `func CheckWritable(dir string) error` in package `env`. It creates and removes a temp file in `dir` and in each existing subdirectory the server writes to (the DB's directory, the torrents directory, the downloads directory). For the paths, use the same helpers `main.go` already uses. On failure it returns an error naming the directory and the current uid, and containing this text: `the Go image runs as uid 65532 (nonroot); if this volume was created by the TypeScript image, run: docker run --rm -v <volume>:/addon busybox chown -R 65532:65532 /addon`.

- [ ] **Step 1: Write failing tests** (`writable_test.go`):
  - A writable temp dir returns nil.
  - A dir with mode 0o555 returns an error containing the dir path and `65532`. Skip it when `os.Geteuid() == 0`.
  - A read-only `downloads` subdirectory is reported even when the root is writable.
- [ ] **Step 2: Run to verify they fail** (`go test -race ./internal/env/`).
- [ ] **Step 3: Implement `CheckWritable`, wire it into `main.go`, and write the Dockerfile, the dockerignore and `compose.go.yaml`**
- [ ] **Step 4: Verify the image**

  1. `docker build -f src/server-go/Dockerfile -t stremio-ncore-addon-go:phase4 .` succeeds.
  2. Run it with a fresh named volume `sna-phase4-fresh` and container name `sna-phase4`. Then `curl -i localhost:3000/` returns index.html, `/api/health` returns ok, and `/settings` returns index.html.
  3. Migration rehearsal: create a volume `sna-phase4-legacy`, fill it as root (`docker run --rm -v sna-phase4-legacy:/addon busybox sh -c 'mkdir -p /addon/config /addon/downloads && touch /addon/config/x'`), then run the Go image on it. It must exit 1 with the `CheckWritable` message. Run the documented chown command, rerun, and it must start.
  4. Run `docker rm -f -v sna-phase4` and `docker volume rm sna-phase4-fresh sna-phase4-legacy`. Record the image size in the report.

- [ ] **Step 5: README section "Switching from the TypeScript image"**:
  1. Stop the TS container.
  2. Back up the volume.
  3. Run the chown command for the named volume and for the host downloads directory (`sudo chown -R 65532:65532 <DOWNLOADS_HOST_DIR>`).
  4. `docker compose -f compose.go.yaml up -d`.
  5. To roll back: chown the files back to root (`0:0`) and start the TS compose file again. The TS image reads the same DB, because goose leaves Drizzle's table alone.
- [ ] **Step 6: CI**: a `docker-go` job that runs `docker build -f src/server-go/Dockerfile .` (no push), using `docker/setup-buildx-action` with the GitHub Actions cache.
- [ ] **Step 7: Run all checks** and confirm PASS.
- [ ] **Step 8: Commit**: `feat(server-go): Go-only Docker image with the embedded client, and a writable-volume check`

---

## Phase 4 gate (manual, after this plan)

The cutover goes ahead only when all of these are true:

- The Phase 3 gate passed: local playback with seeking and seeding, and TorBox playback, both in Stremio.
- One real nCore announce with the Go client was accepted. This runs only with the user's consent.
- The user ran `compose.go.yaml` as their daily addon for a week without falling back to the TS image.

A separate retirement PR then:

- deletes `src/server`, `vite.config.ts`'s fullstack setup, the Drizzle config and scripts, and the TS-only dependencies;
- makes `src/server-go/Dockerfile` the root `Dockerfile` and `compose.go.yaml` the `compose.yaml`;
- points `release` at the Go image;
- removes the `@server/*` path alias;
- merges `go-rewrite` into `main`.
