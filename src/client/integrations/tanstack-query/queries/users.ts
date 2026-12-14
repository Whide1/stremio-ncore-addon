import { api } from '@client/integrations/api';
import { queryOptions } from '@tanstack/react-query';

export const usersQueryOptions = queryOptions({
  queryKey: ['users'],
  queryFn: async () => {
    const { data } = await api.GET('/api/users');
    if (data === undefined) {
      throw new Error('Failed to fetch users');
    }
    return data;
  },
});
