import { Button } from '@client/components/ui/button';
import { useStore } from '@tanstack/react-form';
import type { ComponentProps } from 'react';

import { useFormContext } from './index';

type SubmitButtonProps = Omit<
  ComponentProps<typeof Button>,
  'type' | 'disabled' | 'loading'
> & {
  buttonMode?: 'create' | 'update';
};

export function SubmitButton({ buttonMode = 'create', ...props }: SubmitButtonProps) {
  const form = useFormContext();
  const [isSubmitting, canSubmit, isDirty] = useStore(form.store, (store) => [
    store.isSubmitting,
    store.canSubmit,
    store.isDirty,
  ]);
  const isEnabled = buttonMode === 'create' ? canSubmit : canSubmit && isDirty;
  return <Button {...props} type="submit" disabled={!isEnabled} loading={isSubmitting} />;
}
