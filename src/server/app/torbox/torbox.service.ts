import { env } from '@server/env';
import { logger } from '@server/logger';
import { HttpStatusCode } from '@server/types/http';
import { AppError } from '@server/utils/errors';
import { TorBox, TorBoxError, type FetchAPI } from '@torbox/torbox-api';
import { fetch } from 'undici';

import type { TorboxApiTorrent, TorboxTorrent } from './torbox.types';

const CHECK_CACHED_CHUNK_SIZE = 100;
const DEFAULT_TIMEOUT_MS = 10_000;
const DEFAULT_UPLOAD_TIMEOUT_MS = 30_000;
// Errors TorBox uses when the token itself is bad (as opposed to TorBox being unavailable)
const INVALID_KEY_ERRORS = new Set(['BAD_TOKEN', 'NO_AUTH']);
// TorBox reports a missing item with this error code
const ITEM_NOT_FOUND_ERRORS = new Set(['ITEM_NOT_FOUND', 'NOT_OWNER']);

function mapTorrent(torrent: TorboxApiTorrent): TorboxTorrent {
  return {
    id: torrent.id,
    hash: torrent.hash.toLowerCase(),
    name: torrent.name,
    downloadFinished: torrent.download_finished ?? false,
    progress: torrent.progress ?? 0,
    downloadState: torrent.download_state ?? 'unknown',
    files: (torrent.files ?? []).map((file) => ({
      id: file.id,
      name: file.name,
      shortName: file.short_name,
      size: file.size,
    })),
  };
}

// Logs each request without the token query param, then delegates to undici's fetch.
// undici's fetch and the global fetch types differ slightly, so the SDK boundary is cast.
const loggingFetch = ((input: string | URL | Request, init?: RequestInit) => {
  const loggable = new URL(String(input));
  loggable.searchParams.delete('token');
  logger.debug(`TorBox request: ${init?.method ?? 'GET'} ${loggable.toString()}`);
  const response = fetch(String(input), init as unknown as Parameters<typeof fetch>[1]);
  return response as unknown as ReturnType<FetchAPI>;
}) as FetchAPI;

export class TorboxService {
  private timeoutMs: number;
  private uploadTimeoutMs: number;

  constructor({
    timeoutMs = DEFAULT_TIMEOUT_MS,
    uploadTimeoutMs = DEFAULT_UPLOAD_TIMEOUT_MS,
  }: { timeoutMs?: number; uploadTimeoutMs?: number } = {}) {
    this.timeoutMs = timeoutMs;
    this.uploadTimeoutMs = uploadTimeoutMs;
  }

  private client(apiKey: string, timeoutMs = this.timeoutMs): TorBox {
    return new TorBox({
      apiKey,
      baseUrl: env.TORBOX_API_URL,
      timeoutMs,
      // The SDK retries 429/503 by default. Retries would add seconds to stream requests, so keep the old behaviour.
      maxRetries: 0,
      fetch: loggingFetch,
    });
  }

  private isItemNotFound(error: unknown): boolean {
    return (
      error instanceof TorBoxError &&
      error.error != null &&
      ITEM_NOT_FOUND_ERRORS.has(error.error)
    );
  }

  /** Runs a TorBox call and turns any failure into an AppError the rest of the app understands. */
  private async call<T>(action: string, fn: () => Promise<T>): Promise<T> {
    try {
      return await fn();
    } catch (error) {
      throw this.toAppError(action, error);
    }
  }

  public async validateKey(apiKey: string): Promise<boolean> {
    try {
      await this.client(apiKey).user.getUserData();
      return true;
    } catch (error) {
      if (
        error instanceof TorBoxError &&
        (error.status === HttpStatusCode.UNAUTHORIZED ||
          (error.error != null && INVALID_KEY_ERRORS.has(error.error)))
      ) {
        return false;
      }
      throw new AppError('Could not reach TorBox to verify the API key.', {
        cause: error,
        statusCode: HttpStatusCode.BAD_GATEWAY,
      });
    }
  }

  public async checkCached(apiKey: string, hashes: string[]): Promise<Set<string>> {
    const cached = new Set<string>();
    for (let i = 0; i < hashes.length; i += CHECK_CACHED_CHUNK_SIZE) {
      const chunk = hashes.slice(i, i + CHECK_CACHED_CHUNK_SIZE);
      // TorBox expects one comma-separated `hash` value, not a repeated parameter
      const items = await this.call('check cached torrents', () =>
        this.client(apiKey).torrents.getTorrentCachedAvailability({
          hash: [chunk.join(',')],
          format: 'list',
        }),
      );
      for (const item of (items ?? []) as { hash: string }[]) {
        cached.add(item.hash.toLowerCase());
      }
    }
    return cached;
  }

  public async createTorrent(
    apiKey: string,
    { torrentBuffer, name }: { torrentBuffer: Buffer; name: string },
  ): Promise<{ torrentId: number; hash: string }> {
    const data = await this.call(`add torrent "${name}"`, () =>
      this.client(apiKey, this.uploadTimeoutMs).torrents.createTorrent({
        file: new File([new Uint8Array(torrentBuffer)], `${name}.torrent`),
        name,
        seed: 2,
        allow_zip: false,
      }),
    );
    const created = data as { torrent_id: number; hash: string } | null | undefined;
    if (!created) {
      throw new AppError(`TorBox failed to add torrent "${name}"`, {
        statusCode: HttpStatusCode.BAD_GATEWAY,
      });
    }
    return { torrentId: created.torrent_id, hash: created.hash.toLowerCase() };
  }

  public async getTorrent(
    apiKey: string,
    torrentId: number,
  ): Promise<TorboxTorrent | null> {
    let data: unknown;
    try {
      data = await this.client(apiKey).torrents.getTorrentList({
        id: torrentId,
        bypass_cache: true,
      });
    } catch (error) {
      if (this.isItemNotFound(error)) {
        return null;
      }
      throw this.toAppError(`get torrent ${torrentId}`, error);
    }
    if (!data) {
      return null;
    }
    return mapTorrent(data as TorboxApiTorrent);
  }

  public async findTorrentByHash(
    apiKey: string,
    infoHash: string,
  ): Promise<TorboxTorrent | null> {
    const torrents = await this.listApiTorrents(apiKey, { bypassCache: true });
    const match = torrents.find(
      (torrent) => torrent.hash.toLowerCase() === infoHash.toLowerCase(),
    );
    return match ? mapTorrent(match) : null;
  }

  public async listTorrents(apiKey: string): Promise<TorboxTorrent[]> {
    const torrents = await this.listApiTorrents(apiKey, { bypassCache: true });
    return torrents.map(mapTorrent);
  }

  public async getFinishedHashes(apiKey: string): Promise<Set<string>> {
    const torrents = await this.listApiTorrents(apiKey, { bypassCache: false });
    return new Set(
      torrents
        .filter((torrent) => torrent.download_finished)
        .map((torrent) => torrent.hash.toLowerCase()),
    );
  }

  public async getDownloadLink(
    apiKey: string,
    { torrentId, fileId, userIp }: { torrentId: number; fileId: number; userIp?: string },
  ): Promise<string> {
    const link = await this.call('create a download link', () =>
      this.client(apiKey).torrents.requestTorrentDownloadLink({
        token: apiKey,
        torrent_id: torrentId,
        file_id: fileId,
        ...(userIp ? { user_ip: userIp } : {}),
      }),
    );
    if (!link) {
      throw new AppError('TorBox failed to create a download link', {
        statusCode: HttpStatusCode.BAD_GATEWAY,
      });
    }
    return link as string;
  }

  private async listApiTorrents(
    apiKey: string,
    { bypassCache }: { bypassCache: boolean },
  ): Promise<TorboxApiTorrent[]> {
    let data: unknown;
    try {
      data = await this.client(apiKey).torrents.getTorrentList(
        bypassCache ? { bypass_cache: true } : {},
      );
    } catch (error) {
      if (this.isItemNotFound(error)) {
        return [];
      }
      throw this.toAppError('list torrents', error);
    }
    return (data ?? []) as TorboxApiTorrent[];
  }

  private toAppError(action: string, error: unknown): AppError {
    if (error instanceof TorBoxError) {
      const reason =
        [error.error, error.detail].filter(Boolean).join(': ') || 'unknown error';
      return new AppError(`TorBox failed to ${action}: ${reason}`, {
        cause: error,
        statusCode: HttpStatusCode.BAD_GATEWAY,
      });
    }
    return new AppError(`TorBox request failed while trying to ${action}`, {
      cause: error,
      statusCode: HttpStatusCode.BAD_GATEWAY,
    });
  }
}
