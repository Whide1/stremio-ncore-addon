import { Text } from '@client/components/text';
import { api, unwrap } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { Button, toast } from '@heroui/react';
import { useMutation, useQueryClient } from '@tanstack/react-query';

export function DeleteUser({ user, onClose }: { user: User; onClose: () => void }) {
  const queryClient = useQueryClient();
  const { mutateAsync } = useMutation({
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
        description: `User "${user.username}" has been deleted successfully.`,
        timeout: 5000,
      });
    } catch (error) {
      toast.danger(`Failed to delete user "${user.username}"`, {
        description: (error as Error).message,
        timeout: 10_000,
      });
    }
  };
  return (
    <div className="flex flex-col gap-4">
      <Text as="h3" variant="heading-sm">
        Are you sure you want to delete this user?
      </Text>
      <div className="flex gap-4">
        <Button variant="danger" onPress={handleDelete}>
          Delete User
        </Button>
        <Button variant="tertiary" onPress={onClose}>
          Cancel
        </Button>
      </div>
    </div>
  );
}
