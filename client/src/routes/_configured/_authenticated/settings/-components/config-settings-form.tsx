import { useAppForm } from '@client/components/form';
import { AddonSettingsFields } from '@client/components/form/field-groups/addon-settings-fields';
import { Button } from '@client/components/ui/button';
import { Card, CardContent, CardFooter } from '@client/components/ui/card';
import { api, unwrap } from '@client/integrations/api';
import type { Configuration } from '@client/integrations/api/types';
import { configQueryOptions } from '@client/integrations/tanstack-query/queries/config';
import {
  updateConfigSchema,
  type UpdateConfigRequest,
} from '@client/shared/schemas/config';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';

export function ConfigSettingsForm({ config }: { config: Configuration }) {
  const queryClient = useQueryClient();
  const { mutateAsync } = useMutation({
    mutationFn: async (values: UpdateConfigRequest) => {
      unwrap(await api.PUT('/api/config', { body: values }));
    },
  });
  const form = useAppForm({
    defaultValues: {
      localIp: config.localIp,
      remoteUrl: config.remoteUrl ?? '',
      deleteAfterHitnrun: {
        enabled: config.deleteAfterHitnrun,
        cron: config.deleteAfterHitnrunCron,
      },
      downloadTarget: config.downloadTarget,
      torboxApiKey: '',
      torboxCleanup: { ...config.torboxCleanup },
    },
    onSubmit: async ({ value }) => {
      try {
        await mutateAsync(value);
        toast.success('Settings saved');
        await queryClient.refetchQueries(configQueryOptions);
        form.reset(value);
      } catch (error) {
        toast.error('Could not save settings', {
          description: (error as Error).message,
          duration: 8000,
        });
      }
    },
    validators: {
      onChange: updateConfigSchema,
    },
  });

  return (
    <form.AppForm>
      <form
        onSubmit={(e) => {
          e.preventDefault();
          form.handleSubmit();
        }}
      >
        <Card className="gap-0 py-0">
          <CardContent className="p-6">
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
              hasTorboxApiKey={config.hasTorboxApiKey}
            />
          </CardContent>
          <CardFooter className="justify-end gap-2 border-t border-border bg-muted/40 px-6 py-3 [.border-t]:pt-3">
            <form.Subscribe selector={(state) => state.isDirty}>
              {(isDirty) => (
                <Button
                  type="button"
                  variant="ghost"
                  size="sm"
                  disabled={!isDirty}
                  onClick={() => form.reset()}
                >
                  Discard
                </Button>
              )}
            </form.Subscribe>
            <form.SubmitButton buttonMode="update" size="sm">
              Save changes
            </form.SubmitButton>
          </CardFooter>
        </Card>
      </form>
    </form.AppForm>
  );
}
