import type { DownloadTarget } from '@client/shared/config';
import { defaultTorboxCleanup } from '@client/shared/config';
import { updateConfigSchema } from '@client/shared/schemas/config';
import { render } from '@client/test-utils/render';

import { useAppForm } from '../index';
import { AddonSettingsFields } from './addon-settings-fields';

function AddonSettingsHarness({
  downloadTarget,
  hasTorboxApiKey,
  hitnrunEnabled = false,
  torboxCleanup = defaultTorboxCleanup,
}: {
  downloadTarget: DownloadTarget;
  hasTorboxApiKey?: boolean;
  hitnrunEnabled?: boolean;
  torboxCleanup?: typeof defaultTorboxCleanup;
}) {
  const form = useAppForm({
    defaultValues: {
      localIp: '192.168.1.5',
      remoteUrl: '',
      deleteAfterHitnrun: { enabled: hitnrunEnabled, cron: '0 2 * * *' },
      downloadTarget,
      torboxApiKey: 'key',
      torboxCleanup,
    },
    validators: { onChange: updateConfigSchema },
  });
  return (
    <>
      <form.Subscribe selector={(state) => state.values.torboxCleanup}>
        {(values) => <output data-testid="cleanup">{JSON.stringify(values)}</output>}
      </form.Subscribe>
      <form.Subscribe selector={(state) => state.canSubmit}>
        {(canSubmit) => <output data-testid="can-submit">{String(canSubmit)}</output>}
      </form.Subscribe>
      <AddonSettingsFields
        form={form}
        fields={{
          localIp: 'localIp',
          remoteUrl: 'remoteUrl',
          deleteAfterHitnrun: 'deleteAfterHitnrun',
          downloadTarget: 'downloadTarget',
          torboxApiKey: 'torboxApiKey',
          torboxCleanup: 'torboxCleanup',
        }}
        hasTorboxApiKey={hasTorboxApiKey}
      />
    </>
  );
}

describe('AddonSettingsFields', () => {
  it('shows the download target select', async () => {
    const screen = await render(<AddonSettingsHarness downloadTarget="local" />);

    expect(screen.getByText('Download target', { exact: true })).toBeVisible();
  });

  it('hides key field in local mode', async () => {
    const screen = await render(<AddonSettingsHarness downloadTarget="local" />);

    expect(screen.getByLabelText('TorBox API key').query()).toBeNull();
  });

  it('shows password key field when TorBox selected', async () => {
    const screen = await render(<AddonSettingsHarness downloadTarget="torbox" />);

    const input = screen.getByLabelText('TorBox API key');
    await expect.element(input).toBeVisible();
    expect(input.element().getAttribute('type')).toBe('password');
    expect(screen.getByText('Find it at torbox.app/settings.')).toBeVisible();
  });

  it('shows keep-existing hint when a key is saved', async () => {
    const screen = await render(
      <AddonSettingsHarness downloadTarget="torbox" hasTorboxApiKey />,
    );

    await expect
      .element(screen.getByText('A key is saved. Leave empty to keep it.'))
      .toBeVisible();
  });

  describe('TorBox cleanup fields', () => {
    const labels = [
      'Delete films after (hours without a play)',
      'Delete series after (days without a play)',
      'Remove queued torrents after (hours without a play)',
    ];

    it('shows the four fields with the defaults for TorBox with cleanup on', async () => {
      const screen = await render(
        <AddonSettingsHarness downloadTarget="torbox" hitnrunEnabled />,
      );

      await expect.element(screen.getByLabelText(labels[0]!)).toHaveValue(12);
      await expect.element(screen.getByLabelText(labels[1]!)).toHaveValue(14);
      await expect.element(screen.getByLabelText(labels[2]!)).toHaveValue(24);
      await expect
        .element(
          screen.getByRole('checkbox', {
            name: "Stop seeding series once they are past hit'n'run",
          }),
        )
        .toBeChecked();
    });

    it('hides them in local mode', async () => {
      const screen = await render(
        <AddonSettingsHarness downloadTarget="local" hitnrunEnabled />,
      );

      for (const label of labels) {
        expect(screen.getByLabelText(label).query()).toBeNull();
      }
    });

    it('hides them when cleanup after hit and run is off, and keeps their values', async () => {
      const stored = {
        filmKeepHours: 30,
        seriesKeepDays: 40,
        queueKeepHours: 50,
        stopSeedingSeries: false,
      };
      const screen = await render(
        <AddonSettingsHarness downloadTarget="torbox" torboxCleanup={stored} />,
      );

      expect(screen.getByLabelText(labels[0]!).query()).toBeNull();
      await expect
        .element(screen.getByTestId('cleanup'))
        .toHaveTextContent(JSON.stringify(stored));
    });

    it('keeps an invalid value visible when cleanup is turned off, until it is corrected', async () => {
      const screen = await render(
        <AddonSettingsHarness downloadTarget="torbox" hitnrunEnabled />,
      );
      const films = screen.getByLabelText('Delete films after (hours without a play)');
      await films.fill('0');
      await screen.getByRole('checkbox', { name: /Delete torrents after/ }).click();

      await expect.element(films).toBeVisible();
      await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('false');

      await films.fill('12');
      await expect.element(films).not.toBeInTheDocument();
      await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('true');
    });

    it('says the cron field only drives local downloads in TorBox mode', async () => {
      const screen = await render(
        <AddonSettingsHarness downloadTarget="torbox" hitnrunEnabled />,
      );

      await expect
        .element(screen.getByText(/Only used for local downloads/))
        .toBeVisible();
    });

    it('accepts edits and rejects values out of range', async () => {
      const screen = await render(
        <AddonSettingsHarness downloadTarget="torbox" hitnrunEnabled />,
      );
      const films = screen.getByLabelText(labels[0]!);

      await films.fill('48');
      await expect
        .element(screen.getByTestId('cleanup'))
        .toHaveTextContent(
          JSON.stringify({ ...defaultTorboxCleanup, filmKeepHours: 48 }),
        );
      await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('true');

      for (const bad of ['5', '721', '6.5', '']) {
        await films.fill(bad);
        await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('false');
      }

      const series = screen.getByLabelText(labels[1]!);
      await series.fill('366');
      await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('false');
      await series.fill('365');
      await films.fill('720');
      await expect.element(screen.getByTestId('can-submit')).toHaveTextContent('true');
    });
  });
});
