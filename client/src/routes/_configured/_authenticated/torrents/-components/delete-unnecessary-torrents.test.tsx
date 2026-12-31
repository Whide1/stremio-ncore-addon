vi.mock('@client/integrations/api', () => ({
  api: { DELETE: vi.fn() },
  unwrap: () => undefined,
}));

import { render } from '@client/test-utils/render';

import { DeleteUnnecessaryTorrents } from './delete-unnecessary-torrents';

describe('DeleteUnnecessaryTorrents', () => {
  it('is enabled in TorBox mode and explains the TorBox rules', async () => {
    const screen = await render(<DeleteUnnecessaryTorrents count={2} isTorbox />);

    const button = screen.getByRole('button', { name: 'Clean up (2)' });
    await expect.element(button).toBeEnabled();
    await button.click();
    await expect.element(screen.getByText(/deleted from TorBox/)).toBeVisible();
  });

  it('is disabled with nothing to clean up', async () => {
    const screen = await render(<DeleteUnnecessaryTorrents count={0} isTorbox />);

    await expect.element(screen.getByRole('button', { name: 'Clean up' })).toBeDisabled();
  });

  it('keeps the local wording in local mode', async () => {
    const screen = await render(<DeleteUnnecessaryTorrents count={1} />);

    await screen.getByRole('button', { name: 'Clean up (1)' }).click();
    await expect.element(screen.getByText(/removed from this server/)).toBeVisible();
  });
});
