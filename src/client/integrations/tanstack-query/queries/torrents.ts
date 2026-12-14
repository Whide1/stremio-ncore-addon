import { api, unwrap } from '@client/integrations/api';
import { queryOptions } from '@tanstack/react-query';

import { QueryKeys } from '../keys';

export const torrentsQueryOptions = queryOptions({
  queryKey: [QueryKeys.TORRENTS],
  queryFn: async () => unwrap(await api.GET('/api/torrents')),
});

export const unnecessaryTorrentsQueryOptions = queryOptions({
  queryKey: [QueryKeys.TORRENTS, QueryKeys.UNNECESSARY_TORRENTS],
  queryFn: async () => unwrap(await api.GET('/api/torrents/unnecessary')),
});
