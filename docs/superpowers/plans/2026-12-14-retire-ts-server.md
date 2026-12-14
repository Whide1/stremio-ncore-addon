# Retire the TypeScript Server and Split Client/Server Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Delete the TypeScript server. Restructure the repo so it has `server/` (the Go module) and `client/` (the React app with all its Node tooling), each with its own Dockerfile, and one root `compose.yaml` that starts both.

**Architecture:** The Go server stays the only entry point (ports 3000 and 3443 unchanged, same addon URLs). It no longer embeds the client. Any path no Go route matches is reverse-proxied (GET and HEAD only) to the client container at `CLIENT_URL`. The client container is an unprivileged nginx that serves the Vite build, with an SPA fallback and immutable `/assets/` caching, on internal port 8080 and with no published port.

**Tech Stack:** Go 1.27.5 with chi and `net/http/httputil.ReverseProxy`; pnpm 11 and Vite 8; `nginxinc/nginx-unprivileged` (alpine); Docker Compose; `docker buildx bake`.

**Spec:** the user's request of 2026-12-14 in this conversation, which has no spec document:

- "clean up the old typescript server";
- "server-go should be in the project root" as `server/`;
- "everything related to the client should go under the client/ folder";
- "Both should have different Docker files";
- "within the root of the project there should be one docker compose to handle starting it".

It also includes the user's answers:

- the Go server stays the entry point and proxies SPA paths to the client container;
- the Go module goes in `server/`.

## Global Constraints

- Final layout at the repo root:
  - `server/` holds the Go module, with `server/Dockerfile` and `server/.dockerignore`.
  - `client/` holds the React app plus every Node file: `package.json`, `pnpm-lock.yaml`, `.npmrc`, `pnpm-workspace.yaml`, `.pnpmfile.cjs`, `patches/` (if still needed), the `tsconfig*.json` files, the vite, vitest, oxlint, oxfmt and knip configs, `Dockerfile`, `.dockerignore` and `nginx.conf`. The client sources go in `client/src`.
  - Root keeps: `compose.yaml`, `docker-bake.hcl`, `.env.example`, `README.md`, `LICENSE.md`, `CLAUDE.md`, `docs/`, `.github/`, `.husky/`, `.vscode/` and `.gitignore`.
  - Nothing remains under `src/`.
- Go module path: `github.com/Whide1/stremio-ncore-addon/server`.
- Leave public behaviour unchanged:
  - the `/api/*`, manifest, stream and play routes;
  - `server/openapi.yaml` (3.1.1);
  - ports 3000 (HTTP), 3443 (HTTPS), 6881 tcp/udp (published as 42069 like today);
  - volume name `addon-data` at `/addon`;
  - the downloads bind mount `${DOWNLOADS_HOST_DIR:-./downloads}:/addon/downloads`;
  - server uid 65532 (distroless `static-debian13:nonroot`).
- `CLIENT_URL`: a new optional env var holding an absolute http(s) URL, validated with `p.url`-style rules when set, with no default. When it is empty, unmatched GET and HEAD paths answer `503` with the text `web UI not configured: set CLIENT_URL`. Compose sets it to `http://client:8080`.
- Proxy rules:
  - GET and HEAD only; other methods get 405.
  - `Cookie` and `Authorization` request headers are removed before proxying.
  - Unknown `/api/*` paths stay Go's plain-text 404 and are never proxied.
  - When the client is unreachable, answer `502` with the text `web UI unavailable` within 5 s (dial timeout 2 s, response-header timeout 5 s), and log one warning.
- Client container: nginx listens on `8080`, runs as non-root and publishes no port in compose.
  - `index.html` and SPA fallbacks are sent with `Cache-Control: no-cache`.
  - `/assets/*` gets `Cache-Control: public, max-age=31536000, immutable`, and a missing asset is a 404, never `index.html`.
- Image names: `detarkende/stremio-ncore-addon` (server) and `detarkende/stremio-ncore-addon-client` (client), tagged with `TAG` in `docker-bake.hcl`. The root compose builds locally with `pull_policy: build`.
- Never hand-edit generated files (`schema.gen.ts`, `routeTree.gen.ts`); regenerate them instead.
- Keep the Go server's embedded copies of `torbox-downloading.mp4` and the logo (`internal/static`), so playback never depends on the client container.

## Review Focus

1. **Client container down or not yet started:** API, manifest, stream and play routes keep working. SPA paths get a fast `502 web UI unavailable`, not a hang. This is tested in Task 4 with a closed port.
2. **Credentials leaking to the client container:** the proxied request carries no `Cookie` or `Authorization`. Tested in Task 4 with a backend that records headers.
3. **Routing precedence:** `/api/nope` is a Go 404 and never reaches the backend. `POST /settings` is a 405. `/manifest.json` and `/{token}/stream/...` are answered by Go. Tested in Task 4.
4. **Deep links and asset caching through the whole stack:** a reload on `/settings` gets `index.html` with no-cache, and `/assets/missing.js` gets a 404. Tested in Task 4 with `docker compose up` and curl.
5. **Existing users upgrading** from the single TS container to the new compose: same project name, the same `addon-data` volume and the same downloads mount. The README carries the chown and backup steps, and the server's writable check still names the fix. Covered by the Task 5 docs and checked in Task 4's compose smoke test.

---

### Task 1: Move the Go module to `server/`

**Files:**

- Move: `src/server-go/` → `server/` (with `git mv`)
- Modify: every `*.go` import path; `server/go.mod`; `server/internal/static/static_test.go` (now compares against `../../../src/client/public` until Task 3 moves it); `server/README.md` path mentions; `vite.client.config.ts` (`outDir`); `package.json` (`api:types`, `build:client`); `.gitignore`; `server/Dockerfile` and `server/Dockerfile.dockerignore` (paths only, still built from the repo root); `compose.go.yaml`; `.github/workflows/ci.yml`; `CLAUDE.md` paths

- [ ] **Step 1:** `git mv src/server-go server`. In `go.mod`, set the module path to `github.com/Whide1/stremio-ncore-addon/server`, and rewrite every import with `gofmt -r` or sed. Commit nothing yet.
- [ ] **Step 2:** Fix every path that still names `src/server-go`. Run `grep -rn "src/server-go" --exclude-dir=node_modules --exclude-dir=docs/superpowers .`; it must print nothing, ignoring `docs/superpowers` (historical plans).
- [ ] **Step 3: Verify.**
  - In `server/`: `gofmt -l .` is empty, `go vet ./...` passes and `go test -race ./...` passes.
  - At the root: `pnpm build:client` writes `server/internal/web/dist/index.html`, `pnpm api:types` leaves `schema.gen.ts` unchanged, and `pnpm check` and `pnpm test` pass.
  - `docker build -f server/Dockerfile .` succeeds.
- [ ] **Step 4: Commit:** `refactor: move the Go server to server/`.

### Task 2: Delete the TypeScript server

**Files:**

- Delete:
  - `src/server/`, `vite.config.ts`, `drizzle.config.ts`, the root `Dockerfile`, the root `.dockerignore` and `compose.yaml` (the TS image; Task 4 writes the new one);
  - `server/scripts/compare-streams.sh` and the README's "Parity check" section, since there is nothing left to compare against;
  - `patches/` and its `pnpm-workspace.yaml` entry, if `@types/stremio-addon-sdk` is no longer a dependency.
- Modify:
  - `package.json`:
    - scripts:
      - `dev` = `vite --config vite.client.config.ts`, replacing `dev:go`;
      - `build` = the former `build:client`;
      - drop `preview`, `start`, `studio`, `migration:generate` and the TS `release`;
      - keep `check`, `fmt:*`, `lint:*`, `test*`, `typecheck`, `knip` and `api:types`;
    - dependencies: remove every package only the TS server used, as knip reports them.
  - `pnpm-lock.yaml`: regenerated with `pnpm install`.
  - `pnpm-workspace.yaml`: drop `allowBuilds` entries for removed packages.
  - `tsconfig.json`: drop the `@server/*` path.
  - `tsconfig.test.json`: drop `src/server/typings`.
  - `vitest.config.ts`: the client project only; coverage excludes without the server entries.
  - `knip.json`: client entries only, vite config `vite.client.config.ts`, no drizzle.
  - `oxlint.config.ts`: drop the server override and the `@server/*` `no-restricted-imports` rule, which has nothing left to restrict.
  - `.github/workflows/ci.yml`: `pnpm run build` is now the client build.
  - `CLAUDE.md`: drop "two servers" and "don't modify src/server".
  - `server/README.md`: drop the "Work-in-progress port… TypeScript server stays the source of truth" framing. Keep "Known deliberate differences" retitled as "Differences from the TypeScript server (≤ 0.10)", because users switching need it.

- [ ] **Step 1:** Delete the files above. Then run `pnpm knip` and remove each dependency it reports unused (and only those), then run `pnpm install`.
- [ ] **Step 2: Verify:**
  - `grep -rn "src/server\b\|@server/" --exclude-dir=node_modules --exclude-dir=docs/superpowers --exclude-dir=.git .` prints nothing;
  - `pnpm check`, `pnpm knip`, `pnpm test` and `pnpm build` pass;
  - the Go checks from Task 1 Step 3 still pass;
  - `docker build -f server/Dockerfile .` succeeds.
- [ ] **Step 3: Commit:** `chore: remove the TypeScript server`.

### Task 3: Move the client and its tooling to `client/`

**Files:**

- Move (with `git mv`):
  - `src/client/*` → `client/src/`;
  - `package.json`, `pnpm-lock.yaml`, `.npmrc`, `pnpm-workspace.yaml`, `.pnpmfile.cjs` and `patches/` (if kept) → `client/`;
  - `tsconfig.json`, `tsconfig.app.json`, `tsconfig.test.json`, `vite.client.config.ts` (renamed `vite.config.ts`), `vite.shared.ts` (fold it into `vite.config.ts`, since it has one user now), `vitest.config.ts`, `oxlint.config.ts`, `oxfmt.config.ts` and `knip.json` → `client/`.
- Modify:
  - `client/vite.config.ts`: `root: 'src'`, `build.outDir` `../../server/internal/web/dist` for now (Task 4 changes it to `dist`), dev proxy unchanged.
  - The tsconfigs: `@client/*` → `./src/*`.
  - vitest setup-file paths.
  - `client/package.json`: `api:types` → `openapi-typescript ../server/openapi.yaml -o src/integrations/api/schema.gen.ts`.
  - Public assets: move `client/src/public` → `client/public` and set Vite's `publicDir: '../public'`, so the logo URL in the install guides (`…/client/public/stremio-ncore-addon-logo-rounded.png`) resolves again. `server/internal/static/static_test.go` then compares against `../../../client/public`.
  - `server/Dockerfile`: client stage paths.
  - `.github/workflows/ci.yml`: the Node job uses `working-directory: client`, `pnpm/action-setup` with `package_json_file: client/package.json`, and setup-node `cache-dependency-path: client/pnpm-lock.yaml`.
  - `.vscode/settings.json`: tool paths under `client/node_modules`.
  - `.husky/pre-commit` and `pre-push`: `cd client &&` before the pnpm commands.
  - `.gitignore`.
  - `CLAUDE.md` commands.

- [ ] **Step 1:** Make the moves and edits. `src/` must no longer exist.
- [ ] **Step 2: Verify:**
  - in `client/`: `pnpm install --frozen-lockfile`, `pnpm check`, `pnpm knip`, `pnpm test` and `pnpm build` pass, and `pnpm api:types` leaves `schema.gen.ts` unchanged;
  - the Go checks pass, including `static_test`;
  - `docker build -f server/Dockerfile .` succeeds.
- [ ] **Step 3: Commit:** `refactor: move the client and its tooling to client/`.

### Task 4: Separate images, the Go reverse proxy, one compose file

**Files:**

- Replace `server/internal/web/` (the embed, `dist/.gitkeep` and its tests) with a proxy:
  - `server/internal/web/web.go`: `func Handler(clientURL *url.URL, logger *slog.Logger) http.Handler`, where a nil URL gives the 503 handler;
  - `server/internal/web/web_test.go`.
- Modify:
  - `server/internal/env/env.go` and its test: `ClientURL *url.URL`, from `CLIENT_URL`, optional.
  - `server/router.go`: `Deps.Web http.Handler`, used as the root NotFound. Keep the `/api` NotFound as `http.NotFound`.
  - `server/main.go`.
  - `server/router_test.go` and `contract_test.go`, wherever they built `web.Files()` or `fstest` deps.
- Create:
  - `server/.dockerignore`, replacing `Dockerfile.dockerignore`;
  - `client/Dockerfile`, `client/.dockerignore` and `client/nginx.conf`;
  - root `compose.yaml` and `docker-bake.hcl`.
- Rewrite `server/Dockerfile` with context `server/`: Go build stage plus distroless, and no Node stage.
- Delete `compose.go.yaml`.
- Modify:
  - `client/vite.config.ts`: `outDir: 'dist'`;
  - `client/package.json`: `release` = `docker buildx bake --file ../docker-bake.hcl --push` (`TAG` from the environment);
  - `.gitignore`;
  - `.env.example`: add a commented `CLIENT_URL` for non-Docker runs, `http://localhost:5173`;
  - `.github/workflows/ci.yml`: the `docker-go` job becomes `docker`, which builds both images through bake with `push: false` and the GHA cache, and adds a `docker compose config -q` step.

**Interfaces:**

- Produces: `web.Handler(clientURL *url.URL, logger *slog.Logger) http.Handler`, and env `ClientURL *url.URL` (nil when unset).

- [ ] **Step 1: Write the failing tests** in `server/internal/web/web_test.go`, each against an `httptest.Server` backend that records the requests it receives:
  - `TestProxyServesBackend`: `GET /settings` returns the backend's 200 body, and the backend saw path `/settings` and the query string unchanged.
  - `TestProxyStripsCredentials`: a request with `Cookie: a=b` and `Authorization: Bearer x` reaches the backend with both headers absent.
  - `TestProxyMethods`: `HEAD /` is proxied. `POST /` and `DELETE /` get 405 with an `Allow: GET, HEAD` header, and the backend sees no request.
  - `TestProxyBackendDown`: the backend URL is a closed port (start a server and close it). The response is `502` with body `web UI unavailable`, in under 5 s.
  - `TestNotConfigured`: `Handler(nil, …)` gives `503` with body `web UI not configured: set CLIENT_URL`.
  - In `router_test.go`, `TestUnknownAPIPathNotProxied`: with a recording backend as `Deps.Web`, `GET /api/nope` gets Go's 404 and the backend sees nothing, while `GET /manifest.json` is answered by Go.
  - In the env tests: `CLIENT_URL` unset gives nil; `http://client:8080` parses; `not a url` is an error.
- [ ] **Step 2:** Run `go test ./internal/web ./internal/env .` and expect it to fail to compile or to fail.
- [ ] **Step 3:** Implement the handler with `httputil.ReverseProxy{Rewrite: …}`:
  - `SetURL`, then delete `Cookie` and `Authorization`;
  - `Transport`: a clone of `http.DefaultTransport` with dial timeout 2 s and `ResponseHeaderTimeout` 5 s;
  - `ErrorHandler`: write 502 `web UI unavailable` and log `Warn` with the error.

  Wire `main.go` to `web.Handler(cfg.ClientURL, logger)`.

- [ ] **Step 4:** Run `go test -race ./...`, `go vet ./...` and `gofmt -l .`; all must pass or be empty.
- [ ] **Step 5: Docker files.**
  - `client/Dockerfile`:
    - a `node:26-trixie-slim` build stage: `npm i -g pnpm@<packageManager version>`, copy the lockfile set, `pnpm install --frozen-lockfile --ignore-scripts`, copy the sources, `pnpm build`;
    - then `nginxinc/nginx-unprivileged:<a pinned stable alpine tag you verify exists>` with `dist` and `nginx.conf`;
    - `EXPOSE 8080`.
  - `client/nginx.conf`:
    - `listen 8080`;
    - `location /assets/ { try_files $uri =404; add_header Cache-Control "public, max-age=31536000, immutable"; }`;
    - `location / { try_files $uri /index.html; add_header Cache-Control "no-cache"; }`;
    - `server_tokens off`.
  - Root `compose.yaml`:
    - service `server`:
      - `build: ./server`, `image: stremio-ncore-addon:local`, `pull_policy: build`;
      - `env_file: .env`, with environment `ADDON_DIR: /addon` and `CLIENT_URL: http://client:8080`;
      - today's ports, volumes and restart policy;
      - `depends_on: [client]`;
    - service `client`:
      - `build: ./client`, `image: stremio-ncore-addon-client:local`, `pull_policy: build`;
      - `restart: unless-stopped`, no ports;
    - volume `addon-data`;
    - a header comment that the volume name matches the old single-container `compose.yaml`.
  - `docker-bake.hcl`:
    - a `TAG` variable (default `latest`);
    - targets `server` (context `server`) and `client` (context `client`), each with platforms `linux/amd64` and `linux/arm64` and tags `detarkende/stremio-ncore-addon:${TAG}` and `detarkende/stremio-ncore-addon-client:${TAG}`;
    - group `default` = both.
- [ ] **Step 6: Stack smoke test.** Use a throwaway `.env` copy with dummy nCore credentials; the server starts without logging in. Run `docker compose -p sna-smoke up -d --build`, then check:
  - `curl -si localhost:3000/` and `/settings` give 200 HTML with `cache-control: no-cache`;
  - a real `/assets/<file>` from the built `index.html` gives 200 with `immutable`;
  - `/assets/missing.js` gives 404;
  - `/api/nope` gives a plain 404;
  - `/api/config/is-configured` gives 200 JSON.

  Then run `docker compose -p sna-smoke stop client` and confirm `/settings` gives 502 while `/api/config/is-configured` still gives 200. Finally run `docker compose -p sna-smoke down -v`, which removes only this project's own volume.

- [ ] **Step 7: Verify:**
  - in `client/`: `pnpm check`, `pnpm knip`, `pnpm test` and `pnpm build` pass;
  - `docker buildx bake --file docker-bake.hcl --set '*.platform=linux/amd64'` builds both images.
- [ ] **Step 8: Commit:** `feat: separate client and server images behind one compose file`.

### Task 5: Docs

**Files:**

- `README.md`: a short "Development" section pointing to `server/README.md` and `client/` commands, and an "Upgrading from 0.10" section.
- `server/README.md`:
  - Commands, with `CLIENT_URL` explained.
  - Frontend: the dev flow runs `go run .` with `CLIENT_URL=http://localhost:5173` and `pnpm dev` in `client/`. Either URL works; Vite's proxy is kept.
  - Docker: the compose services.
  - "Switching from the TypeScript image", rewritten as "Upgrading from 0.10": stop, back up, chown the volume and the downloads directory to 65532, then `docker compose up -d --build`. The rollback is to check out the old tag, chown back to root and run `docker compose up -d`.
- `docs/installation-guides/advanced/advanced.md`, `docs/installation-guides/beginners/local-only.md` and `docs/installation-guides/beginners/remote-with-domain.md`: compose samples with the two services (`detarkende/stremio-ncore-addon` and `detarkende/stremio-ncore-addon-client`), `CLIENT_URL`, and the uid 65532 chown note for the downloads directory. Use the image tag the user picks at plan approval (see the open decisions in the hand-off).
- `CLAUDE.md`: architecture section for the two containers and the proxy, plus commands.

- [ ] **Step 1:** Write the docs. Every command in them must be one that Task 4's smoke test or the CI runs.
- [ ] **Step 2: Verify:** `grep -rn "src/\|compose.go.yaml\|build:client\|dev:go\|server-go" README.md CLAUDE.md server/README.md docs/installation-guides docs/client-setup` prints nothing.
- [ ] **Step 3: Commit:** `docs: document the client and server split`.

## Delivery

A new gh-stack on `go-rewrite`, one layer per task: `cleanup/1-move-server`, `cleanup/2-delete-ts`, `cleanup/3-move-client`, `cleanup/4-split-images` and `cleanup/5-docs`. They go up as draft PRs titled "Retire TS server (n/5): …". Merging `go-rewrite` into `main` and publishing images stay with the user.
