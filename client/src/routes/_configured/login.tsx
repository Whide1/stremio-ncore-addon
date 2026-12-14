import { AuthShell } from '@client/components/auth-shell';
import { useAppForm } from '@client/components/form';
import { Card } from '@client/components/ui/card';
import { api, unwrap } from '@client/integrations/api';
import { meOrNullQueryOptions } from '@client/integrations/tanstack-query/queries/me';
import { loginSchema, type LoginCredentials } from '@client/shared/schemas/login';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { createFileRoute, redirect, useRouter } from '@tanstack/react-router';
import { useLayoutEffect, useRef } from 'react';
import { toast } from 'sonner';

export const Route = createFileRoute('/_configured/login')({
  beforeLoad: async ({ context }) => {
    const me = await context.queryClient.ensureQueryData(meOrNullQueryOptions);
    if (me) {
      throw redirect({ to: '/account' });
    }
  },
  component: RouteComponent,
});

function RouteComponent() {
  const router = useRouter();
  const firstFieldRef = useRef<HTMLInputElement>(null);
  const { mutateAsync } = useMutation({
    mutationFn: async (values: LoginCredentials) => {
      unwrap(
        await api.POST('/api/login', {
          body: values,
          signal: AbortSignal.timeout(6_000), // 6 second timeout
        }),
      );
    },
  });
  const queryClient = useQueryClient();

  useLayoutEffect(() => {
    firstFieldRef.current?.focus();
  }, []);

  const form = useAppForm({
    validators: {
      onChange: loginSchema,
    },
    onSubmit: async ({ formApi, value }) => {
      try {
        await mutateAsync(value);
        toast.success('Signed in', { duration: 3000 });
        await queryClient.refetchQueries(meOrNullQueryOptions);
        await router.invalidate();
      } catch (error) {
        toast.error('Sign in failed', {
          description: (error as Error)?.message,
          duration: 5000,
        });
        formApi.reset();
        firstFieldRef.current?.focus();
      }
    },
    defaultValues: {
      username: '',
      password: '',
    },
  });

  return (
    <AuthShell title="Sign in" description="Use your SNA account to manage the addon.">
      <Card className="p-6">
        <form.AppForm>
          <form
            className="flex flex-col gap-5"
            onSubmit={(e) => {
              e.preventDefault();
              form.handleSubmit();
            }}
          >
            <form.AppField name="username">
              {(field) => (
                <field.TextField
                  required
                  label="Username"
                  ref={firstFieldRef}
                  autoComplete="username"
                  autoCapitalize="none"
                  spellCheck={false}
                />
              )}
            </form.AppField>
            <form.AppField name="password">
              {(field) => (
                <field.TextField
                  required
                  type="password"
                  label="Password"
                  autoComplete="current-password"
                />
              )}
            </form.AppField>

            <form.SubmitButton className="mt-1 w-full">Sign in</form.SubmitButton>
          </form>
        </form.AppForm>
      </Card>
    </AuthShell>
  );
}
