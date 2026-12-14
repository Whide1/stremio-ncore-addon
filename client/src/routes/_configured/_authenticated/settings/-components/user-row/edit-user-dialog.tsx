import { useAppForm } from '@client/components/form';
import { UpdateUserFields } from '@client/components/form/field-groups/update-user-fields';
import { Button } from '@client/components/ui/button';
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@client/components/ui/dialog';
import { api, unwrap } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { updateUserSchema, type UpdateUserRequest } from '@client/shared/schemas/user';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { toast } from 'sonner';

export function EditUserDialog({
  user,
  isMe,
  open,
  onOpenChange,
}: {
  user: User;
  isMe: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>
            {isMe ? 'Edit your profile' : `Edit ${user.username}`}
          </DialogTitle>
          <DialogDescription>
            The language and resolutions decide which streams are listed first.
          </DialogDescription>
        </DialogHeader>
        {/* Mounted only while open, so the form starts from the saved values each time. */}
        <EditUserForm user={user} isMe={isMe} onDone={() => onOpenChange(false)} />
      </DialogContent>
    </Dialog>
  );
}

function EditUserForm({
  user,
  isMe,
  onDone,
}: {
  user: User;
  isMe: boolean;
  onDone: () => void;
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
        toast.success(isMe ? 'Profile updated' : `${value.username} updated`);
        onDone();
      } catch (error) {
        toast.error(
          isMe ? 'Could not update your profile' : `Could not update ${user.username}`,
          {
            description: (error as Error).message,
            duration: 10_000,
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
      className="flex flex-col gap-6"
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
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline">
              Cancel
            </Button>
          </DialogClose>
          <form.SubmitButton buttonMode="update">Save changes</form.SubmitButton>
        </DialogFooter>
      </form.AppForm>
    </form>
  );
}
