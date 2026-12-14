const { del } = vi.hoisted(() => ({
  del: vi.fn(async () => ({ data: undefined, response: new Response(null) })),
}));
vi.mock('@client/integrations/api', () => ({
  api: { DELETE: del },
  unwrap: () => undefined,
}));

import type { TorrentSummary } from '@client/integrations/api/types';
import { render } from '@client/test-utils/render';

import { TorrentRow } from './torrent-row';

const GiB = 1024 ** 3;

const torrent: TorrentSummary = {
  infoHash: 'abc123',
  name: 'Example.Movie.2024.1080p.WEB-DL.H264',
  progress: 0.42,
  size: 4 * GiB,
  downloaded: 1.68 * GiB,
  path: '/downloads/example',
  files: [
    {
      name: 'Example.Movie.2024.1080p.mkv',
      path: 'a.mkv',
      size: 4 * GiB,
      progress: 0.42,
    },
    { name: 'Example.Movie.2024.srt', path: 'a.srt', size: 80_000, progress: 1 },
  ],
  viewers: [{ userId: 1, username: 'anna', firstWatchedAt: 0, lastWatchedAt: 0 }],
};

function renderRow(props: Partial<React.ComponentProps<typeof TorrentRow>> = {}) {
  return render(
    <div className="dark bg-background p-6">
      <ul className="rounded-xl border bg-card">
        <TorrentRow torrent={torrent} {...props} />
      </ul>
    </div>,
  );
}

describe('TorrentRow', () => {
  beforeEach(() => del.mockClear());

  it('summarises the torrent', async () => {
    const screen = await renderRow({ isUnnecessary: true });

    expect(screen.getByRole('heading', { name: torrent.name })).toBeVisible();
    expect(screen.getByText('1.68 GiB of 4 GiB')).toBeVisible();
    expect(screen.getByText(/2 files/)).toBeVisible();
    expect(screen.getByText(/Watched by anna/)).toBeVisible();
    expect(screen.getByText('Unnecessary')).toBeVisible();
    expect(screen.getByRole('progressbar', { name: torrent.name })).toBeVisible();
  });

  it('expands the file list', async () => {
    const screen = await renderRow();

    const toggle = screen.getByRole('button', { name: 'Show files' });
    await toggle.click();

    expect(screen.getByRole('list', { name: 'Files' })).toBeVisible();
    expect(screen.getByText('Example.Movie.2024.srt')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Hide files' })).toHaveAttribute(
      'aria-expanded',
      'true',
    );
  });

  it('deletes only after confirming', async () => {
    const screen = await renderRow();

    await screen.getByRole('button', { name: 'Delete torrent' }).click();
    await expect.element(screen.getByRole('dialog')).toBeVisible();

    await screen.getByRole('button', { name: 'Cancel' }).click();
    expect(del).not.toHaveBeenCalled();

    await screen.getByRole('button', { name: 'Delete torrent' }).click();
    await screen.getByRole('button', { name: 'Delete torrent' }).last().click();

    await expect.poll(() => del.mock.calls.length).toBe(1);
    expect(del).toHaveBeenCalledWith('/api/torrents/{infoHash}', {
      params: { path: { infoHash: 'abc123' } },
    });
  });

  it('cannot delete TorBox torrents', async () => {
    const screen = await renderRow({ torrent: { ...torrent, source: 'torbox' } });

    expect(screen.getByText('TorBox')).toBeVisible();
    expect(screen.getByRole('button', { name: 'Delete torrent' }).query()).toBeNull();
  });
});
