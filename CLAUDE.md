# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

A self-hostable Stremio addon that streams torrents from nCore, the Hungarian private tracker. The addon logs in with the owner's nCore account, lists and ranks torrents for a title by each user's language and resolution preferences, and plays them in one of two ways. It either downloads the torrent locally and seeds it back to nCore, or it hands the torrent to TorBox and streams from TorBox's CDN. Several Stremio users share one nCore account through per-user API tokens. A React web UI handles setup, settings, users and torrent management.

## Architecture

One container, defined in the root `compose.yaml` and built by `server/Dockerfile` (context: the repo root), with two source folders:

- `server/`: the Go server (chi, goose, anacrolix torrent client, modernc SQLite). It is the only entry point (ports 3000 and 3443, torrent port 6881). It answers `/api/*`, the manifest, streams and playback itself. Any other GET or HEAD path is served from the built web UI in `WEB_DIR` (the image sets `/web`; `internal/web/static.go`: real file, else `index.html`, 404 for a missing `/assets/` file). For development, `CLIENT_URL` instead reverse-proxies those paths to the Vite dev server with the `Cookie` and `Authorization` headers stripped: 503 `web UI not configured: set CLIENT_URL` when neither is set, 502 `web UI unavailable` when the dev server is down. It replaced the TypeScript server (v0.10 and earlier; see the git history and tags). `server/README.md` covers its layout, dev setup and the **list of deliberate behavioural differences from the TypeScript server**. Keep that list current when you add a difference.
- `client/`: the React SPA (TanStack Router/Query/Form, shadcn/ui, Tailwind) with all Node tooling. It has no Dockerfile of its own: `server/Dockerfile` has a node stage that runs `pnpm build` and copies `client/dist` into the image.

### Client UI components

The UI components in `client/src/components/ui` are shadcn/ui (Radix primitives, Tailwind v4), copied into the repo and owned by it: edit them in place (Button's `loading` prop and `destructive-soft` variant, Badge `warning`, Alert `success` and Progress `indicatorClassName` are local additions). Add a new one from `client/` with `pnpm dlx shadcn@latest add <name>` (`components.json` maps the aliases to `@client/...`). Then check the result: the CLI once wrote `import { cn } from "cn"` and installed the unrelated npm package `cn` instead of using `@client/lib/utils`, and it adds packages to `dependencies`, while this project keeps all UI packages in `devDependencies`. Theme tokens live in `client/src/theme.css`. The app is dark-only. Toasts use sonner (`import { toast } from 'sonner'`). `vitest.config.ts` loads the Tailwind plugin, because shadcn components get their size and layout from utility classes.

### API contract

`server/openapi.yaml` (OpenAPI **3.1.1**, `additionalProperties: false`) is the hand-written contract for `/api/*`:

- The client's typed fetch layer is generated from it: `pnpm api:types` (in `client/`) writes `schema.gen.ts` in the client's `integrations/api` folder. Never hand-edit the generated file.
- The client calls the API through `openapi-fetch` (`index.ts` in the same folder, `unwrap`).
- Shared client types and schemas live in the client's `shared/` folder.
- `server/contract_test.go` validates every operation against the spec, and fails if a route is missing or unspecified.
- CI fails if `schema.gen.ts` is stale.

`openapi-typescript` needs TypeScript 5.x, while the project uses TS 7. `client/.pnpmfile.cjs` pins that peer dependency. The lockfile records the file's checksum, so every Dockerfile that runs `pnpm install --frozen-lockfile` must COPY it.

### Go server shape

- `main.go` and `router.go` are at the module root, with no `cmd/`. Everything else is `internal/<module>` (`auth`, `config`, `ncore`, `stream`, `torbox`, `torrentengine`, `playback`, `web` for the proxy, and so on).
- Migrations use goose with its own `goose_db_version` table. A baseline migration adopts a database created by the TS server. Drizzle's `__drizzle_migrations` table is only read, never written, so users could roll back to the TS image until the first new goose migration. `00002_torbox_cleanup` is that migration, so the TS rollback ended with it.
- The image is distroless `static-debian13:nonroot` (uid 65532) and needs `CGO_ENABLED=0`. At startup the server checks that `ADDON_DIR`, `config/` and `downloads/` are writable.
- The placeholder video and logo are embedded (`internal/static`), so playback never depends on the client container.
- The TorBox client is hand-written. Do **not** use `torbox-sdk-go`: it prints requests, including the Bearer API key, to stdout.

## Commands

From `client/` (pnpm 11; husky runs `pnpm check` on commit, and `check`, `test` and `build` on push):

```sh
pnpm check                     # oxfmt --check, oxlint, tsc (app + test projects)
pnpm fmt:fix && pnpm lint:fix
pnpm test                      # vitest: client project (Playwright chromium)
pnpm vitest run path/to/file.test.ts           # single file
pnpm vitest run -t "test name"                 # single test by name
pnpm knip                      # unused code and dependencies
pnpm build                     # Vite build into client/dist
pnpm dev                       # Vite dev server proxying /api etc. to the Go server on :3000
pnpm api:types                 # regenerate the client API types from ../server/openapi.yaml
```

From `server/`:

```sh
ADDON_DIR=./addon-dev go run .            # also needs NCORE_USERNAME / NCORE_PASSWORD; add CLIENT_URL=http://localhost:5173 to proxy to `pnpm dev`
go test -race ./...
go test -race ./internal/stream -run TestName
go vet ./... && gofmt -l .
```

From the repo root (Docker):

```sh
docker compose up -d --build   # builds and starts the addon; reads .env
docker buildx bake --file docker-bake.hcl   # builds the release image (TAG selects the tag; add `--set '*.platform=linux/amd64' --load` for a local build); `pnpm release` in client/ adds --push
```

## Git workflow

Port phases go up as GitHub stacked PRs, made with the `gh-stack` extension, on top of `go-rewrite`. The local `gh` is 2.45, and its `gh pr edit` is broken, so set PR titles and bodies with `gh api -X PATCH repos/Whide1/stremio-ncore-addon/pulls/<n> -f title=… -F body=@file`. Plans live in `docs/superpowers/plans/`.

## Safety rules specific to this project

- Never log or return the nCore password or cookies, torrent passkeys, user API tokens or the TorBox API key.
- Telemetry (`internal/telemetry`) stays opt-in and private: never call `otel.SetTracerProvider`, `SetMeterProvider`, `SetTextMapPropagator` or `global.SetLoggerProvider` (`anacrolix/torrent` would export through them), and never use `otelhttp` or any automatic HTTP instrumentation. Span and metric attributes are only counts, durations, booleans, status codes, the media type, the target and the nCore torrent ID, never a URL, token, cookie, key, username, IP address, search text or torrent name. Do not use `RecordError` or `err.Error()` in a span status. `observability_test.go` checks this.
- Don't trigger real nCore downloads or tracker announces without the owner's explicit consent. They affect hit-and-run status on a private-tracker account.
- Don't spoof another torrent client's identity (peer ID or user agent) without the owner's decision.
- Don't change the owner's TorBox account settings.
- With Docker, remove only containers and volumes you created. Never run `docker system prune` or `docker volume prune`.
