import { useAppForm } from '@client/components/form';
import { UpdateUserFields } from '@client/components/form/field-groups/update-user-fields';
import { api, unwrap } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { updateUserSchema, type UpdateUserRequest } from '@client/shared/schemas/user';
import { Button, toast } from '@heroui/react';
import { useMutation, useQueryClient } from '@tanstack/react-query';

export function EditUserForm({
  user,
  isMe,
  onClose,
}: {
  user: User;
  isMe: boolean;
  onClose: () => void;
}) {
  const queryClient = useQueryClient();
  const { mutateAsync } = useMutation({
    mutationFn: async (data: UpdateUserRequest) => {
      return unwrap(
        await api.PUT('/api/users/{userId}', {
          params: { path: { userId: user.id } },
          body: data,
        }),
      );
    },
  });
  const form = useAppForm({
    validators: {
      onChange: updateUserSchema,
    },
    defaultValues: {
      username: user.username,
      preferredLanguage: user.preferredLanguage,
      preferredResolutions: user.preferredResolutions,
    },
    onSubmit: async ({ value }) => {
      try {
        await mutateAsync(value);
        await queryClient.invalidateQueries({ queryKey: [QueryKeys.USERS] });
        if (isMe) {
          await queryClient.invalidateQueries({ queryKey: [QueryKeys.ME] });
        }
        await queryClient.refetchQueries();
        toast.success('User updated', {
          description: isMe
            ? 'Your user details have been updated successfully.'
            : `User details for "${user.username}" have been updated successfully.`,
          timeout: 5000,
        });
        onClose();
      } catch (error) {
        toast.danger(
          isMe
            ? 'Failed to update your user details'
            : `Failed to update user "${user.username}"`,
          {
            description: (error as Error).message,
            timeout: 10_000,
          },
        );
      }
    },
  });

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        form.handleSubmit();
      }}
      className="flex flex-col gap-4"
    >
      <form.AppForm>
        <UpdateUserFields
          form={form}
          fields={{
            username: 'username',
            preferredLanguage: 'preferredLanguage',
            preferredResolutions: 'preferredResolutions',
          }}
        />
        <div className="flex gap-4">
          <form.SubmitButton buttonMode="update">Update User</form.SubmitButton>
          <Button onPress={onClose} type="button">
            Cancel
          </Button>
        </div>
      </form.AppForm>
    </form>
  );
}
