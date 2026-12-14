import { ConfirmDialog } from '@client/components/confirm-dialog';
import { api, unwrap } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';

export function DeleteUserDialog({
  user,
  open,
  onOpenChange,
}: {
  user: User;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const queryClient = useQueryClient();
  const { mutateAsync, isPending } = useMutation({
    mutationFn: async () => {
      unwrap(
        await api.DELETE('/api/users/{userId}', {
          params: { path: { userId: user.id } },
        }),
      );
    },
  });

  const handleDelete = async () => {
    try {
      await mutateAsync();
      await queryClient.refetchQueries({ queryKey: [QueryKeys.USERS] });
      toast.success('User deleted', {
        description: `${user.username} can no longer stream through the addon.`,
      });
      onOpenChange(false);
    } catch (error) {
      toast.error(`Could not delete ${user.username}`, {
        description: (error as Error).message,
        duration: 10_000,
      });
    }
  };

  return (
    <ConfirmDialog
      open={open}
      onOpenChange={onOpenChange}
      title={`Delete ${user.username}?`}
      description="Their addon URL stops working right away. This cannot be undone."
      confirmLabel="Delete user"
      onConfirm={handleDelete}
      isPending={isPending}
    />
  );
}
