# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A self-hostable Stremio addon that streams torrents from nCore, the Hungarian private tracker. The addon logs in with the owner's nCore account, lists and ranks torrents for a title by each user's language and resolution preferences, and plays them in one of two ways. It either downloads the torrent locally and seeds it back to nCore, or it hands the torrent to TorBox and streams from TorBox's CDN. Several Stremio users share one nCore account through per-user API tokens. A React web UI handles setup, settings, users and torrent management.

## Two servers, one client

The repo has two backends, both in transition:

- `src/server`: the original TypeScript server (Hono, Drizzle/SQLite, WebTorrent). It is what the root `Dockerfile`, `compose.yaml` and `pnpm release` ship. On the `go-rewrite` branch it is the behavioural reference: **do not modify it.**
- `src/server-go`: the Go port (chi, goose, anacrolix torrent client, modernc SQLite). It lives on the long-running `go-rewrite` branch, which is draft PR #6 into `main`. Its own Docker setup is `src/server-go/Dockerfile` and `compose.go.yaml`. `src/server-go/README.md` covers its layout, dev setup, the parity-check script and the **list of deliberate behavioural differences from the TS server**. Keep that list current when you add a difference.
- `src/client`: the React SPA (TanStack Router/Query/Form, HeroUI, Tailwind). Both servers serve it:
  - The TS server serves it through `@vite-fullstack`.
  - The Go server embeds a client-only Vite build (`vite.client.config.ts` → `src/server-go/internal/web/dist`, `//go:embed all:dist`) and falls back to `index.html` for SPA routes.

### API contract

`src/server-go/openapi.yaml` (OpenAPI **3.1.1**, `additionalProperties: false`) is the hand-written contract for `/api/*`:

- The client's typed fetch layer is generated from it: `pnpm api:types` → `src/client/integrations/api/schema.gen.ts`. Never hand-edit the generated file.
- The client calls the API through `openapi-fetch` (`src/client/integrations/api/index.ts`, `unwrap`).
- Shared client types and schemas live in `src/client/shared/`.
- An oxlint rule forbids `@server/*` imports from `src/client`.
- `src/server-go/contract_test.go` validates every operation against the spec, and fails if a route is missing or unspecified.
- CI fails if `schema.gen.ts` is stale.

`openapi-typescript` needs TypeScript 5.x, while the project uses TS 7. `.pnpmfile.cjs` pins that peer dependency. The lockfile records the file's checksum, so every Dockerfile that runs `pnpm install --frozen-lockfile` must COPY it.

### Go server shape

- `main.go` and `router.go` are at the module root, with no `cmd/`. Everything else is `internal/<module>`, roughly one package per TS module (`auth`, `config`, `ncore`, `stream`, `torbox`, `torrentengine`, `playback`, and so on).
- Migrations use goose with its own `goose_db_version` table. A baseline migration adopts a database created by the TS server. Drizzle's `__drizzle_migrations` table is only read, never written, so users can roll back to the TS image until the first new goose migration.
- The image is distroless `static-debian13:nonroot` (uid 65532) and needs `CGO_ENABLED=0`. At startup the server checks that `ADDON_DIR`, `config/` and `downloads/` are writable.
- The TorBox client is hand-written. Do **not** use `torbox-sdk-go`: it prints requests, including the Bearer API key, to stdout.

## Commands

From the repo root (pnpm 11; husky runs `pnpm check` on commit, and `check`, `test` and `build` on push):

```sh
pnpm check                     # oxfmt --check, oxlint, tsc (app + test projects)
pnpm fmt:fix && pnpm lint:fix
pnpm test                      # vitest: server project (node) + client project (Playwright chromium)
pnpm vitest run path/to/file.test.ts           # single file
pnpm vitest run -t "test name"                 # single test by name
pnpm build                     # full TS server + client build
pnpm dev                       # TS server in dev mode (reads .env)
pnpm api:types                 # regenerate the client API types from openapi.yaml
pnpm build:client              # client-only build into src/server-go/internal/web/dist
pnpm dev:go                    # Vite dev server proxying /api etc. to the Go server on :3000
```

Run these from `src/server-go`:

```sh
ADDON_DIR=./addon-dev go run .            # also needs NCORE_USERNAME / NCORE_PASSWORD
go test -race ./...
go test -race ./internal/stream -run TestName
go vet ./... && gofmt -l .
```

Build the Go image from the repo root, because the build context is the root:

```sh
docker build -f src/server-go/Dockerfile -t stremio-ncore-addon-go .
```

## Git workflow

Port phases go up as GitHub stacked PRs, made with the `gh-stack` extension, on top of `go-rewrite`. The local `gh` is 2.45, and its `gh pr edit` is broken, so set PR titles and bodies with `gh api -X PATCH repos/Whide1/stremio-ncore-addon/pulls/<n> -f title=… -F body=@file`. Plans live in `docs/superpowers/plans/`.

## Safety rules specific to this project

- Never log or return the nCore password or cookies, torrent passkeys, user API tokens or the TorBox API key.
- Don't trigger real nCore downloads or tracker announces without the owner's explicit consent. They affect hit-and-run status on a private-tracker account.
- Don't spoof another torrent client's identity (peer ID or user agent) without the owner's decision.
- Don't change the owner's TorBox account settings.
- With Docker, remove only containers and volumes you created. Never run `docker system prune` or `docker volume prune`.
