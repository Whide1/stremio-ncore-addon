import {
  FieldDescription,
  FieldLegend,
  FieldSeparator,
  FieldSet,
} from '@client/components/ui/field';
import type { DownloadTarget } from '@client/shared/config';

import { withFieldGroup } from '../index';

const downloadTargetOptions: { label: string; value: DownloadTarget }[] = [
  { label: 'Local (this server)', value: 'local' },
  { label: 'TorBox', value: 'torbox' },
];

export const AddonSettingsFields = withFieldGroup({
  defaultValues: {
    localIp: '',
    remoteUrl: '',
    deleteAfterHitnrun: {
      enabled: true,
      cron: '0 2 * * *',
    },
    downloadTarget: 'local' as DownloadTarget,
    torboxApiKey: '',
  },
  props: {} as { hasTorboxApiKey?: boolean },
  render: function AddonSettingsFields({ group, hasTorboxApiKey }) {
    return (
      <div className="flex flex-col gap-8">
        <FieldSet className="gap-4">
          <div className="flex flex-col gap-1">
            <FieldLegend className="mb-0">Network</FieldLegend>
            <FieldDescription>
              The addresses Stremio uses to reach this server.
            </FieldDescription>
          </div>
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <group.AppField name="localIp">
              {(field) => (
                <field.TextField
                  required
                  label="Local IP address"
                  placeholder="192.168.1.10"
                  inputMode="decimal"
                  description="This server's address on your home network."
                />
              )}
            </group.AppField>
            <group.AppField name="remoteUrl">
              {(field) => (
                <field.TextField
                  label="Remote URL"
                  type="url"
                  placeholder="https://sna.example.com"
                  description="Optional. For streaming away from home."
                />
              )}
            </group.AppField>
          </div>
        </FieldSet>

        <FieldSeparator />

        <FieldSet className="gap-4">
          <div className="flex flex-col gap-1">
            <FieldLegend className="mb-0">Downloads</FieldLegend>
            <FieldDescription>
              Where torrents are downloaded, and when finished ones are cleaned up.
            </FieldDescription>
          </div>
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <group.AppField name="downloadTarget">
              {(field) => (
                <field.SelectField
                  required
                  label="Download target"
                  options={downloadTargetOptions}
                />
              )}
            </group.AppField>
            <group.Subscribe selector={(state) => state.values.downloadTarget}>
              {(downloadTarget) =>
                downloadTarget === 'torbox' ? (
                  <group.AppField name="torboxApiKey">
                    {(field) => (
                      <field.TextField
                        required={!hasTorboxApiKey}
                        type="password"
                        autoComplete="off"
                        label="TorBox API key"
                        description={
                          hasTorboxApiKey
                            ? 'A key is saved. Leave empty to keep it.'
                            : 'Find it at torbox.app/settings.'
                        }
                      />
                    )}
                  </group.AppField>
                ) : null
              }
            </group.Subscribe>
          </div>
          <div className="grid grid-cols-1 gap-4 md:grid-cols-2">
            <group.AppField name="deleteAfterHitnrun.enabled">
              {(field) => (
                <field.CheckboxField description="Frees disk space once a torrent no longer needs seeding.">
                  Delete torrents after hit&apos;n&apos;run
                </field.CheckboxField>
              )}
            </group.AppField>
            <group.Subscribe
              selector={(state) => state.values.deleteAfterHitnrun.enabled}
            >
              {(enabled) =>
                enabled ? (
                  <group.AppField name="deleteAfterHitnrun.cron">
                    {(field) => (
                      <field.TextField
                        required
                        label="Cleanup schedule"
                        spellCheck={false}
                        description="Cron syntax. 0 2 * * * runs daily at 02:00."
                      />
                    )}
                  </group.AppField>
                ) : null
              }
            </group.Subscribe>
          </div>
        </FieldSet>
      </div>
    );
  },
});
