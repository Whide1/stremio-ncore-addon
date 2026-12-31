import { AuthShell } from '@client/components/auth-shell';
import { useAppForm } from '@client/components/form';
import { AddonSettingsFields } from '@client/components/form/field-groups/addon-settings-fields';
import { CreateUserFields } from '@client/components/form/field-groups/create-user-fields';
import { Card } from '@client/components/ui/card';
import { api, unwrap } from '@client/integrations/api';
import { isConfiguredQueryOptions } from '@client/integrations/tanstack-query/queries/config';
import { defaultTorboxCleanup, type DownloadTarget } from '@client/shared/config';
import {
  createConfigSchema,
  type CreateConfigRequest,
} from '@client/shared/schemas/config';
import { Language, Resolution } from '@client/shared/user';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router';
import { useLayoutEffect, useRef } from 'react';
import { toast } from 'sonner';

export const Route = createFileRoute('/setup')({
  component: RouteComponent,
  beforeLoad: async ({ context }) => {
    const isConfigured = await context.queryClient.ensureQueryData(
      isConfiguredQueryOptions,
    );
    if (isConfigured) {
      throw redirect({ to: '/login' });
    }
  },
});

function getLocalIpDefaultValue() {
  const urlHostname = window.location.hostname;
  const isCurrentUrlIpv4Address = urlHostname.match(/^(\d{1,3}\.){3}\d{1,3}(:\d+)?$/);
  return isCurrentUrlIpv4Address ? urlHostname : '';
}

function RouteComponent() {
  const router = useRouter();

  const firstFieldRef = useRef<HTMLInputElement>(null);

  const { mutateAsync } = useMutation({
    mutationFn: async (values: CreateConfigRequest) => {
      unwrap(
        await api.POST('/api/config', {
          body: values,
          signal: AbortSignal.timeout(6_000),
        }),
      );
    },
  });

  const queryClient = useQueryClient();

  useLayoutEffect(() => {
    firstFieldRef.current?.focus();
  }, []);

  const form = useAppForm({
    validators: {
      onChange: createConfigSchema,
    },
    defaultValues: {
      localIp: getLocalIpDefaultValue(),
      remoteUrl: '',
      deleteAfterHitnrun: {
        enabled: true,
        cron: '0 2 * * *',
      },
      downloadTarget: 'local' as DownloadTarget,
      torboxApiKey: '',
      torboxCleanup: { ...defaultTorboxCleanup },
      admin: {
        username: '',
        password: '',
        preferredLanguage: undefined as unknown as Language,
        preferredResolutions: [] as Resolution[],
      },
    },
    onSubmit: async ({ value }) => {
      try {
        await mutateAsync(value);
        toast.success('Setup complete', {
          description: 'You can now log in with your admin account.',
          duration: 5000,
        });
        await queryClient.refetchQueries(isConfiguredQueryOptions);
        await router.invalidate();
      } catch (error) {
        toast.error('Setup failed', {
          description: (error as Error)?.message,
          duration: 5000,
        });
        firstFieldRef.current?.focus();
      }
    },
  });

  return (
    <AuthShell
      title="Set up SNA"
      description="Connect the addon to your network and create the admin account. You can change all of this later in Settings."
      className="max-w-2xl"
    >
      <form.AppForm>
        <form
          className="flex flex-col gap-6"
          onSubmit={(e) => {
            e.preventDefault();
            form.handleSubmit();
          }}
        >
          <Card className="gap-6 p-6">
            <SetupStep
              step={1}
              title="Addon"
              description="How Stremio reaches this server and where torrents go."
            />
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
            />
          </Card>

          <Card className="gap-6 p-6">
            <SetupStep
              step={2}
              title="Admin account"
              description="Manages settings, users and torrents. Its preferences rank the streams it sees."
            />
            <CreateUserFields
              form={form}
              fields={{
                username: 'admin.username',
                password: 'admin.password',
                preferredLanguage: 'admin.preferredLanguage',
                preferredResolutions: 'admin.preferredResolutions',
              }}
            />
          </Card>

          <form.SubmitButton size="lg" className="w-full">
            Complete setup
          </form.SubmitButton>
        </form>
      </form.AppForm>
    </AuthShell>
  );
}

function SetupStep({
  step,
  title,
  description,
}: {
  step: number;
  title: string;
  description: string;
}) {
  return (
    <div className="flex items-start gap-3">
      <span
        aria-hidden="true"
        className="flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/15 text-xs font-semibold text-link"
      >
        {step}
      </span>
      <div className="flex flex-col gap-0.5">
        <h2 className="font-semibold leading-6">
          <span className="sr-only">Step {step}: </span>
          {title}
        </h2>
        <p className="text-sm text-muted-foreground">{description}</p>
      </div>
    </div>
  );
}
