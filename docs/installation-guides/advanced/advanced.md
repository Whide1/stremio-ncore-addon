# Setup details for advanced users

## Docker compose sample

```yaml
services:
  server:
    image: detarkende/stremio-ncore-addon:latest
    environment:
      - NCORE_USERNAME=
      - NCORE_PASSWORD=
      - CLIENT_URL=http://client:8080
    ports:
      - target: 3000 # Port for HTTP
        published: 3000
        protocol: tcp
      - target: 3443 # Port for HTTPS (if you handle HTTPS yourself, you don't need this exposed)
        published: 3443
        protocol: tcp
      - target: 6881 # Torrent seeding (the container's TORRENT_PORT, default 6881)
        published: 42069 # Host port to forward for seeding
        protocol: tcp
      - target: 6881
        published: 42069
        protocol: udp
    volumes:
      - type: bind
        source: /srv/stremio-ncore-addon/downloads
        target: /addon
    depends_on:
      - client
    restart: unless-stopped

  # The web UI. The server proxies to it, so it publishes no port.
  client:
    image: detarkende/stremio-ncore-addon-client:latest
    restart: unless-stopped
```

The addon is two containers. The `server` is the only one you expose; it answers the API, the manifest and the streams, and proxies every other page to the `client` (the web UI) at `CLIENT_URL`.

The `server` runs as uid 65532, not root. The directory you mount at `/addon` must be owned by that user, or the addon exits at startup with an error naming the directory. Use a dedicated directory, not a shared media folder, because the chown takes it away from other services such as Samba or Plex:

```sh
sudo mkdir -p /srv/stremio-ncore-addon/downloads
sudo chown -R 65532:65532 /srv/stremio-ncore-addon/downloads
```

> [!WARNING]
> The samples use the `latest` tag. Until the addon reaches V1, consider pinning a version tag instead (the same tag on both images).
>
> Upgrading to newer minor versions might need manual changes (e.g. changing environment variables or volumes), it could lead to downtime.
>
> Once the project reaches V1, these things should be more stable and breaking changes will only occur during major upgrades.

## Required environment variables

| Variable name    | Description                    |
| ---------------- | ------------------------------ |
| `NCORE_USERNAME` | Username to your nCore account |
| `NCORE_PASSWORD` | Password to your nCore account |

## Optional environment variables

| Variable name   | Description                                                                                                                                                                                                                                                                                         |
| --------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `CLIENT_URL`    | URL of the web UI container (an http or https URL). Set it to `http://client:8080` as in the sample. Without it, the server answers every page with `503 web UI not configured: set CLIENT_URL`. |
| `PORT`          | Port where the server will run. If you change this, don't forget to change the target port as well.                                                                                                                                                                                                 |
| `HTTPS_PORT`    | Port where the HTTPS server will run. If you change this, don't forget to change the target port as well. (If you put the addon behind a reverse proxy to get HTTPS, you don't need to expose this port at all, but if you choose to setup the addon in "local only" mode, then this is necessary). |
| `ADDON_DIR`     | The directory where the addon will place all its files. If you use docker, the default value is `/addon` and you should instead change where the volume is mounted, but if you run it without docker, then you have to supply this manually                                                         |
| `TORRENTS_DIR`  | The directory where the addon will place the torrent files. By default, it will be `ADDON_DIR`/torrents                                                                                                                                                                                             |
| `DOWNLOADS_DIR` | The directory where the addon will place the downloaded files. By default, it will be `ADDON_DIR`/downloads                                                                                                                                                                                         |
| `CONFIG_DIR`    | The directory where the addon will place the configuration files (e.g. SQLite db file). By default, it will be `ADDON_DIR`/config                                                                                                                                                                   |
| `NCORE_URL`     | The URL of nCore. It's set by default, but if for some reason nCore changes URLs again and the addon isn't maintained by that point, then you can just change it yourself.                                                                                                                          |
| `CINEMETA_URL`  | The URL of Cinemeta. It's set by default, but if for some reason Cinemeta changes URLs again and the addon isn't maintained by that point, then you can just change it yourself.                                                                                                                    |

> [!TIP]
> If you would like to place the torrents, the config and the downloads into 3 separate places (so not everything in the same dir),
> then I recommend setting the env vars manually (e.g. `DOWNLOADS_DIR=/my-downloads/dir`)
> and mounting individual volumes for them.

## Stremio client setup

To add the addon to Stremio follow the [Client Setup Guide](../../client-setup/client-setup.md).

## "Local only" setup

The addon automatically listens on three ports:

- an HTTP server (port defined by the `PORT` env var - default is 3000)
- an HTTPS server (port defined by the `HTTPS_PORT` env var - default is 3443). If the incoming request is for `https://x-x-x-x.local-ip.medicmobile.org`, then the server provides the SSL certificate, which is fetched from `https://local-ip.medicmobile.org/keys` every hour.
- the torrent server listens on the port defined by the `TORRENT_PORT` env var inside the container (default is 6881). Publish it (e.g. host port 42069 to container port 6881, TCP and UDP) to seed torrents.

All of these ports spin up automatically, but it's up to you to expose them from the docker container.
If you put the addon behind a reverse proxy, then You don't need to expose the `HTTPS_PORT`.

However, if you want to use the local-only mode, then you need to expose the HTTPS port (you can expose both ports, but you will likely only need the HTTPS port).
