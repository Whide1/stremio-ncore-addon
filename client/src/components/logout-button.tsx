import { api, unwrap } from '@client/integrations/api';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRouter } from '@tanstack/react-router';
import { toast } from 'sonner';

/** Logs out, then refetches `me` so the router sends the user to the login page. */
export function useLogout() {
  const queryClient = useQueryClient();
  const router = useRouter();
  const { mutateAsync, isPending } = useMutation({
    mutationFn: async () => {
      const result = await api.POST('/api/logout');
      if (result.response.status !== 401) {
        unwrap(result);
      }
    },
  });

  const logout = async () => {
    try {
      await mutateAsync();
      toast.success('Signed out');
      await queryClient.refetchQueries({ queryKey: [QueryKeys.ME] });
      await router.invalidate();
    } catch (error) {
      toast.error('Sign out failed', {
        description: (error as Error).message,
        duration: 10_000,
      });
    }
  };

  return { logout, isPending };
}
