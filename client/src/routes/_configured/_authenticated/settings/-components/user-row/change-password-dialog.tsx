import { useAppForm } from '@client/components/form';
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
import {
  updatePasswordSchema,
  type UpdatePasswordRequest,
} from '@client/shared/schemas/user';
import { useMutation } from '@tanstack/react-query';
import { toast } from 'sonner';

export function ChangePasswordDialog({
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
      <DialogContent className="sm:max-w-md">
        <DialogHeader>
          <DialogTitle>
            {isMe ? 'Change your password' : `Change ${user.username}'s password`}
          </DialogTitle>
          <DialogDescription>
            The password is for this web interface only. The addon URL keeps working.
          </DialogDescription>
        </DialogHeader>
        <ChangePasswordForm user={user} isMe={isMe} onDone={() => onOpenChange(false)} />
      </DialogContent>
    </Dialog>
  );
}

function ChangePasswordForm({
  user,
  isMe,
  onDone,
}: {
  user: User;
  isMe: boolean;
  onDone: () => void;
}) {
  const { mutateAsync } = useMutation({
    mutationFn: async (data: UpdatePasswordRequest) => {
      unwrap(
        await api.PUT('/api/users/{userId}/password', {
          params: { path: { userId: user.id } },
          body: data,
        }),
      );
    },
  });
  const form = useAppForm({
    onSubmit: async ({ value }) => {
      try {
        await mutateAsync(value);
        toast.success('Password changed');
        onDone();
      } catch (error) {
        toast.error(
          isMe
            ? 'Could not change your password'
            : `Could not change ${user.username}'s password`,
          {
            description: (error as Error).message,
            duration: 10_000,
          },
        );
      }
    },
    validators: {
      onChange: updatePasswordSchema,
    },
    defaultValues: {
      password: '',
    },
  });

  return (
    <form
      className="flex flex-col gap-6"
      onSubmit={(e) => {
        e.preventDefault();
        form.handleSubmit();
      }}
    >
      <form.AppForm>
        {/* Lets password managers tie the new password to the right account. */}
        <input
          type="text"
          name="username"
          autoComplete="username"
          value={user.username}
          readOnly
          hidden
        />
        <form.AppField name="password">
          {(field) => (
            <field.TextField
              type="password"
              required
              label="New password"
              autoComplete="new-password"
              autoFocus
            />
          )}
        </form.AppField>
        <DialogFooter>
          <DialogClose asChild>
            <Button type="button" variant="outline">
              Cancel
            </Button>
          </DialogClose>
          <form.SubmitButton>Change password</form.SubmitButton>
        </DialogFooter>
      </form.AppForm>
    </form>
  );
}
