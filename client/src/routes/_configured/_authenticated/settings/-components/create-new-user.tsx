import { useAppForm } from '@client/components/form';
import {
  CreateUserFields,
  createUserFormDefaultValues,
} from '@client/components/form/field-groups/create-user-fields';
import { Button } from '@client/components/ui/button';
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@client/components/ui/dialog';
import { api, unwrap } from '@client/integrations/api';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { createUserSchema, type CreateUserRequest } from '@client/shared/schemas/user';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { PlusIcon } from 'lucide-react';
import { useState } from 'react';
import { toast } from 'sonner';

export function CreateNewUser() {
  const [isOpen, setIsOpen] = useState(false);

  return (
    <Dialog open={isOpen} onOpenChange={setIsOpen}>
      <DialogTrigger asChild>
        <Button size="sm" variant="outline">
          <PlusIcon aria-hidden="true" />
          New user
        </Button>
      </DialogTrigger>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader>
          <DialogTitle>New user</DialogTitle>
          <DialogDescription>
            They get their own addon URL. Share the username and password so they can sign
            in here and copy it.
          </DialogDescription>
        </DialogHeader>
        <CreateUserForm onDone={() => setIsOpen(false)} />
      </DialogContent>
    </Dialog>
  );
}

function CreateUserForm({ onDone }: { onDone: () => void }) {
  const queryClient = useQueryClient();
  const { mutateAsync } = useMutation({
    mutationFn: async (data: CreateUserRequest) => {
      unwrap(await api.POST('/api/users', { body: data }));
    },
  });
  const form = useAppForm({
    onSubmit: async ({ value }) => {
      try {
        await mutateAsync(value);
        toast.success('User created', {
          description: `${value.username} can now sign in.`,
        });
        await queryClient.refetchQueries({ queryKey: [QueryKeys.USERS] });
        onDone();
      } catch (error) {
        toast.error('Could not create the user', {
          description: (error as Error).message,
          duration: 10_000,
        });
      }
    },
    defaultValues: createUserFormDefaultValues,
    validators: { onChange: createUserSchema },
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
        <CreateUserFields
          form={form}
          fields={{
            username: 'username',
            password: 'password',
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
          <form.SubmitButton>Create user</form.SubmitButton>
        </DialogFooter>
      </form.AppForm>
    </form>
  );
}
