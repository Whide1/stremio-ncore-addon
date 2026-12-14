import { api, unwrap } from '@client/integrations/api';
import { queryOptions } from '@tanstack/react-query';

import { QueryKeys } from '../keys';

export const isConfiguredQueryOptions = queryOptions({
  queryKey: [QueryKeys.IS_CONFIGURED],
  queryFn: async (context) => {
    const data = unwrap(
      await api.GET('/api/config/is-configured', { signal: context.signal }),
    );
    return data.isConfigured;
  },
});

export const configQueryOptions = queryOptions({
  queryKey: [QueryKeys.CONFIG],
  queryFn: async (context) =>
    unwrap(await api.GET('/api/config', { signal: context.signal })),
});
