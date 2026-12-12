import { Hono } from 'hono';

import { useCookieAuth } from '../auth';
import { getConfig } from '../config/config.utils';
import { torboxStore } from '../torbox/index';
import { torrentStore } from './torrent.store';
import type { TorrentSummaryWithViewers } from './torrent.types';

export const torrentRoutes = new Hono()
  .basePath('/api')
  .get('/torrents', useCookieAuth('adminOnly'), async (c) => {
    const torrents: TorrentSummaryWithViewers[] =
      getConfig()?.downloadTarget === 'torbox'
        ? await torboxStore.getStoreStats()
        : await torrentStore.getStoreStats();
    return c.json(torrents);
  })
  .get('/torrents/unnecessary', useCookieAuth('adminOnly'), async (c) => {
    // TorBox torrents live on TorBox and are not managed by the addon's cleanup.
    const unnecessaryTorrents =
      getConfig()?.downloadTarget === 'torbox'
        ? []
        : await torrentStore.getUnnecessaryTorrents();
    return c.json(unnecessaryTorrents);
  })
  .delete('/torrents/unnecessary', useCookieAuth('adminOnly'), async (c) => {
    const results = await torrentStore.deleteUnnecessaryTorrents();
    const response = {
      deleted: results.deleted,
      failed: results.failed.map(({ torrent, error }) => ({
        torrent,
        error: { message: error.message },
      })),
    };
    return c.json(response);
  })
  .delete('/torrents/:infoHash', useCookieAuth('adminOnly'), async (c) => {
    const { infoHash } = c.req.param();
    await torrentStore.deleteTorrent(infoHash);
    return c.json({ message: 'Successfully deleted torrent.' });
  });
