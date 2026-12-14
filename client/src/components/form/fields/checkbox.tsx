import { Checkbox } from '@client/components/ui/checkbox';
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from '@client/components/ui/field';
import { useId, type ComponentProps, type ReactNode } from 'react';

import { useFieldContext } from '../index';

type CheckboxFieldProps = Omit<
  ComponentProps<typeof Checkbox>,
  'children' | 'checked' | 'onCheckedChange' | 'name' | 'id'
> & {
  children?: ReactNode;
  description?: ReactNode;
};

export function CheckboxField({
  children,
  description,
  className,
  ...props
}: CheckboxFieldProps) {
  const field = useFieldContext<boolean>();
  const id = useId();
  const descriptionId = `${id}-description`;
  const isInvalid = !field.state.meta.isValid;

  return (
    <Field
      orientation="horizontal"
      data-invalid={isInvalid || undefined}
      className={className}
    >
      <Checkbox
        {...props}
        id={id}
        name={field.name}
        checked={field.state.value}
        onCheckedChange={(checked) => field.handleChange(checked === true)}
        onBlur={field.handleBlur}
        aria-invalid={isInvalid || undefined}
        aria-describedby={description ? descriptionId : undefined}
      />
      <FieldContent>
        <FieldLabel htmlFor={id} className="font-normal">
          {children}
        </FieldLabel>
        {description && (
          <FieldDescription id={descriptionId}>{description}</FieldDescription>
        )}
        {isInvalid && <FieldError errors={field.state.meta.errors} />}
      </FieldContent>
    </Field>
  );
}
