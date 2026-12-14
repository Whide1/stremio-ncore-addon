import { ErrorState } from '@client/components/states';
import { Skeleton } from '@client/components/ui/skeleton';
import { configQueryOptions } from '@client/integrations/tanstack-query/queries/config';
import { useQuery } from '@tanstack/react-query';

import { ConfigSettingsForm } from './config-settings-form';

export function ConfigSettings() {
  const query = useQuery(configQueryOptions);
  if (query.isPending) {
    return <Skeleton className="h-112 rounded-xl" aria-label="Loading settings" />;
  }
  if (query.isError) {
    return (
      <ErrorState
        title="Could not load the settings"
        error={query.error}
        onRetry={() => query.refetch()}
        isRetrying={query.isFetching}
      />
    );
  }
  return <ConfigSettingsForm config={query.data} />;
}
