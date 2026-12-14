import { api } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { queryOptions } from '@tanstack/react-query';

import { QueryKeys } from '../keys';

async function fetchMe({ signal }: { signal: AbortSignal }): Promise<User | null> {
  const { data, response } = await api.GET('/api/users/me', { signal });
  if (response.status === 401) {
    return null;
  }
  if (data === undefined) {
    throw new Error('Failed to fetch user profile');
  }
  return data;
}

export const meOrNullQueryOptions = queryOptions({
  queryKey: [QueryKeys.ME],
  queryFn: fetchMe,
});
