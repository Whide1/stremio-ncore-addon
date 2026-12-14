import { AddonUrl } from '@client/components/addon-url';
import { Link } from '@client/components/link';
import { PageHeader } from '@client/components/page';
import { Badge } from '@client/components/ui/badge';
import { buttonVariants } from '@client/components/ui/button';
import { Card } from '@client/components/ui/card';
import { languageOptions } from '@client/constants/languages';
import { resolutionOptions } from '@client/constants/resolutions';
import { manifestUrl } from '@client/integrations/api';
import { configQueryOptions } from '@client/integrations/tanstack-query/queries/config';
import { useSuspenseQuery } from '@tanstack/react-query';
import { createFileRoute } from '@tanstack/react-router';
import { GlobeIcon, HouseWifiIcon, SlidersHorizontalIcon } from 'lucide-react';

export const Route = createFileRoute('/_configured/_authenticated/account')({
  component: RouteComponent,
});

function RouteComponent() {
  const { me } = Route.useRouteContext();
  const { data: config } = useSuspenseQuery(configQueryOptions);

  const { localUrl, remoteUrl } = config;

  const manifest = manifestUrl(me.token);
  const { origin } = window.location;

  const localManifestUrl = manifest.replace(origin, localUrl);
  const remoteManifestUrl = remoteUrl ? manifest.replace(origin, remoteUrl) : null;

  const language =
    languageOptions.find((option) => option.value === me.preferredLanguage)?.label ??
    me.preferredLanguage;
  // Keep the option order (highest resolution first), not the order they were saved in.
  const resolutions = resolutionOptions.filter((option) =>
    me.preferredResolutions.includes(option.value),
  );

  return (
    <div className="flex max-w-3xl flex-col">
      <PageHeader
        title={`Welcome, ${me.username}`}
        description="Install the addon in Stremio with one of these links. They contain your personal token, so keep them to yourself."
      />

      <div className="flex flex-col gap-4">
        <AddonUrl
          icon={HouseWifiIcon}
          url={localManifestUrl}
          label="Local URL"
          description="For devices on your home network."
        />
        {remoteManifestUrl && (
          <AddonUrl
            icon={GlobeIcon}
            url={remoteManifestUrl}
            label="Remote URL"
            description="For devices anywhere, over the internet."
          />
        )}

        <Card className="flex-row flex-wrap items-center justify-between gap-4 p-5">
          <div className="flex flex-col gap-2">
            <h2 className="text-sm font-semibold">Stream preferences</h2>
            <div className="flex flex-wrap items-center gap-1.5">
              <Badge variant="primary">{language}</Badge>
              {resolutions.map((resolution) => (
                <Badge key={resolution.value} variant="secondary">
                  {resolution.label}
                </Badge>
              ))}
            </div>
          </div>
          <Link
            to="/settings"
            className={buttonVariants({ variant: 'outline', size: 'sm' })}
          >
            <SlidersHorizontalIcon aria-hidden="true" />
            Change
          </Link>
        </Card>
      </div>
    </div>
  );
}
