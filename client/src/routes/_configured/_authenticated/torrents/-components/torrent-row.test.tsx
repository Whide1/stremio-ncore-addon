const { del } = vi.hoisted(() => ({
  del: vi.fn(async () => ({ data: undefined, response: new Response(null) })),
}));
const { unwrapResult, toastError } = vi.hoisted(() => ({
  unwrapResult: { error: null as Error | null },
  toastError: vi.fn(),
}));
vi.mock('@client/integrations/api', () => ({
  api: { DELETE: del },
  unwrap: () => {
    if (unwrapResult.error) {
      throw unwrapResult.error;
    }
  },
}));
vi.mock('sonner', async (importOriginal) => ({
  ...(await importOriginal<typeof import('sonner')>()),
  toast: { success: vi.fn(), error: toastError },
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
  beforeEach(() => {
    del.mockClear();
    toastError.mockClear();
    unwrapResult.error = null;
  });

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

  it('shows no TorBox badges for a local torrent', async () => {
    const screen = await renderRow({
      torrent: { ...torrent, state: 'seeding', lastPlayedAt: Date.now() },
    });

    expect(screen.getByText('TorBox').query()).toBeNull();
    expect(screen.getByText('Seeding').query()).toBeNull();
    expect(screen.getByText(/Last played/).query()).toBeNull();
  });

  describe('in TorBox mode', () => {
    const torbox: TorrentSummary = { ...torrent, source: 'torbox', state: 'seeding' };
    const ago = (hours: number) => Date.now() - hours * 3_600_000;

    it.each([
      ['queued', 'Queued'],
      ['downloading', 'Downloading'],
      ['seeding', 'Seeding'],
      ['paused', 'Seeding paused'],
      ['finished', 'Finished'],
      ['failed', 'Failed'],
    ] as const)('shows the %s state', async (state, label) => {
      const screen = await renderRow({ torrent: { ...torbox, state } });

      expect(screen.getByText('TorBox')).toBeVisible();
      expect(screen.getByText(label, { exact: true })).toBeVisible();
    });

    it('shows the episode and age for a series', async () => {
      const screen = await renderRow({
        torrent: { ...torbox, lastVideoId: 'tt123:2:5', lastPlayedAt: ago(72) },
      });

      expect(screen.getByText(/Last played S02E05, 3 days ago/)).toBeVisible();
    });

    it('shows only the age for a film', async () => {
      const screen = await renderRow({
        torrent: { ...torbox, lastVideoId: 'tt123', lastPlayedAt: ago(72) },
      });

      expect(screen.getByText(/Last played 3 days ago/)).toBeVisible();
    });

    it('shows only the age for an id it cannot read', async () => {
      const screen = await renderRow({
        torrent: { ...torbox, lastVideoId: 'tt123:a:b', lastPlayedAt: ago(48) },
      });

      expect(screen.getByText(/Last played 2 days ago/)).toBeVisible();
    });

    it('shows nothing when nobody played it', async () => {
      const screen = await renderRow({ torrent: torbox });

      expect(screen.getByText(/Last played/).query()).toBeNull();
    });

    it('warns about a hit and run before deleting', async () => {
      const screen = await renderRow({ torrent: torbox });

      await screen.getByRole('button', { name: 'Delete torrent' }).click();
      await expect
        .element(screen.getByText(/can cause a hit'n'run on nCore/))
        .toBeVisible();

      await screen.getByRole('button', { name: 'Delete torrent' }).last().click();
      await expect.poll(() => del.mock.calls.length).toBe(1);
      expect(del).toHaveBeenCalledWith('/api/torrents/{infoHash}', {
        params: { path: { infoHash: 'abc123' } },
      });
    });

    it('says a queued entry only leaves the queue', async () => {
      const screen = await renderRow({ torrent: { ...torbox, state: 'queued' } });

      await screen.getByRole('button', { name: 'Delete torrent' }).click();
      await expect
        .element(screen.getByText(/only removed from the TorBox queue/))
        .toBeVisible();
      expect(screen.getByText(/hit'n'run on nCore/).query()).toBeNull();
    });

    it('toasts the text error when the server answers 404', async () => {
      unwrapResult.error = new Error('torrent not found on TorBox');
      const screen = await renderRow({ torrent: torbox });

      await screen.getByRole('button', { name: 'Delete torrent' }).click();
      await screen.getByRole('button', { name: 'Delete torrent' }).last().click();

      await expect.poll(() => toastError.mock.calls.length).toBe(1);
      expect(toastError).toHaveBeenCalledWith(
        'Could not delete the torrent',
        expect.objectContaining({ description: 'torrent not found on TorBox' }),
      );
    });
  });
});
