![banner](./docs/stremio-ncore-addon-banner.png)

# nCore addon

A self-hostable Stremio addon that lets you stream content straight from nCore.

https://github.com/user-attachments/assets/9fa6c837-78de-44fe-b1da-ae63ff44631e

> [!WARNING]
> This project is very much in its alpha phase. The setup is still a bit rough and even a full rewrite is not out of the picture. It's the early days of the project, so don't expect stability yet, but feel free to experiment with it.
> When you update, expect new or removed env vars and new or removed volumes from the docker compose config.

> [!IMPORTANT]
> I maintain this project in my free time as a hobby. Feel free to leave suggestions or feedback in the form of issues, but don't _expect_ free labor. Rude or entitled issues will be deleted without explanation.
> The project is source-available, meaning that I currently don't accept contributions.

## FAQ

### What is Stremio?

<details>
<summary>
View answer
</summary>

Stremio is a media hub for your Smart TV, phone, or computer, just like Netflix, Disney+, or other services.

The differe is that Stremio doesn't provide any media sources by default, you have to use addons for that.

Learn more about Stremio [here](https://www.stremio.com/), or download the apps [here](https://www.stremio.com/downloads).

</details>

### What is this addon?

<details>
<summary>
View answer
</summary>

This project is an addon that connects your nCore account to Stremio. Without an addon, stremio will show no "streams" for any media.

Once you configure this addon, you will be able to click on any movie/show and you will see a list of all torrents for that particular media from nCore.

The addon will even rank them based on your configured preferences (language + resolution).

</details>

### What do I need to get started?

<details>
<summary>
View answer
</summary>

- nCore account (that isn't banned)
- A computer to host this program on
  - Docker needs to be installed
  - Needs enough free space where the downloaded files will fit.
  - This computer should ideally always be on (because it needs to seed the files back to nCore)
- A device that can run Stremio (newer LG/Samsung Smart TVs, an Android TV box, or just a laptop/PC)

</details>

## Features

- Self-hostable. The downloading PC/server can be anywhere and you can stream remotely.
- Seeds torrents after download.
- Saves torrent files and downloads to disk. If you come back the next day, the files will already be downloaded, so you won't have to wait too long.
- Configurable to delete torrents when you no longer have to seed them. (Hit'n'run checker)
- Multiple users without having to tell your nCore password to anyone.
- Recommendations and torrent ordering based on user preferences (Language + Resolution).
- Automatic HTTPS on LAN.

## Setup

**Server**: the computer where you will host this addon.

**Client**: the device where you will watch the content through the Stremio app.

### Beginner guide

If you're not familiar with selfhosting, follow one of these guides:

- [Remotely accessible beginner's guide](./docs/installation-guides/beginners/remote-with-domain.md) (Use this if you want to share the addon with friends and family, or you want to use it outside of your own home network. Requires you to buy or have a domain).

- ["Local only" beginner's guide](./docs/installation-guides/beginners/local-only.md) (Use this if you only want to use the addon in your home network. You don't need your own domain for this.)

### Advanced guide

[If you know your way around selfhosting and Docker, follow this guide.](./docs/installation-guides/advanced/advanced.md)

## Upgrading from 0.10

0.10 was the last TypeScript release: one container run as root. The addon is now a Go server plus a web UI container (`server` and `client` in `compose.yaml`). It runs as uid 65532, and the compose service was renamed from `stremio-ncore-addon` to `server`, so the old container has to be stopped first or it keeps ports 3000 and 3443 as an orphan. Your data is kept: the `addon-data` volume and the downloads mount have the same names.

From the folder of your existing checkout:

```sh
# 1. Stop the old stack (before pulling the new code)
docker compose down

# 2. Back up the volume (docker volume ls shows the name, e.g. stremio-ncore-addon_addon-data)
docker run --rm -v stremio-ncore-addon_addon-data:/addon -v "$PWD":/backup busybox \
  tar czf /backup/addon-data-backup.tar.gz -C /addon .

# 3. Give the volume and the downloads directory (DOWNLOADS_HOST_DIR, ./downloads by default) to uid 65532
docker run --rm -v stremio-ncore-addon_addon-data:/addon busybox chown -R 65532:65532 /addon
sudo chown -R 65532:65532 ./downloads

# 4. Pull the new code and start it
git pull
docker compose up -d --build
```

To roll back, run `docker compose down`, check out the 0.10 release (`git fetch --tags && git checkout 0.10.0`), chown the volume and the downloads directory back to root (`chown -R 0:0`) and run `docker compose up -d`. The Go server leaves Drizzle's migration table alone, so the TypeScript image can read the database until the first new Go migration is applied. See [server/README.md](./server/README.md) for details.

## Development

- `server/` is the Go server (API, manifest, streams, playback). See [server/README.md](./server/README.md) for its layout, commands and Docker setup.
- `client/` is the React web UI. From `client/`: `pnpm dev` (Vite dev server), `pnpm check`, `pnpm test`, `pnpm build`, and `pnpm api:types` to regenerate the API types from `server/openapi.yaml`.
- `docker compose up -d --build` in the repo root builds and starts both containers.
- `docker buildx bake` in the repo root builds both images; `pnpm release` in `client/` does the same with `--push`.

## TorBox

Instead of downloading torrents on your own server, the addon can hand them to [TorBox](https://torbox.app) and stream from TorBox's servers.

**Enabling it:** open **Settings** (or the setup page), set **Download target** to **TorBox** and paste your API key from [torbox.app/settings](https://torbox.app/settings). The key is checked when you save and is never shown again or included in stream links.

**How it works:**

- In the stream list, `⚡ TorBox` means TorBox already has the torrent and it plays instantly. `⏳ Downloads on TorBox first` means it hasn't been downloaded yet.
- When you play a stream TorBox doesn't have yet, the addon uploads the nCore `.torrent` file to TorBox and Stremio plays a short "Downloading on TorBox" video. Try again after a few minutes.
- Torrents are uploaded with seeding turned on, so TorBox seeds them back to nCore with your passkey.
- Torrents already downloaded on your server keep seeding, whichever download target you choose.

> [!WARNING]
> TorBox seeds from a cluster of IP addresses, and nCore isn't on TorBox's list of verified private trackers. Using TorBox with nCore is at your own risk. Test it with a single torrent first.

## Roadmap

- [x] Admin panel for torrents
- [x] Sort torrents based on user preferences
- [x] Add database + install flow in WebUI to replace most environment variables
- [x] Integrate with [local-ip.medicmobile.org](https://local-ip.medicmobile.org/) to allow https for local network
- [ ] Add more unit tests to backend
- [ ] Add unit tests to frontend
