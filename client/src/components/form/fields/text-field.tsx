import {
  Field,
  FieldDescription,
  FieldError,
  FieldLabel,
} from '@client/components/ui/field';
import { Input } from '@client/components/ui/input';
import { useId, type ComponentProps, type ReactNode } from 'react';

import { useFieldContext } from '../index';
import { requiredMarkClass } from './required-mark';

type TextFieldProps = Omit<
  ComponentProps<typeof Input>,
  'name' | 'value' | 'onChange' | 'onBlur' | 'id'
> & {
  label?: ReactNode;
  description?: ReactNode;
};

export function TextField({ label, description, className, ...props }: TextFieldProps) {
  const field = useFieldContext<string>();
  const id = useId();
  const descriptionId = `${id}-description`;
  const isInvalid = field.state.meta.isDirty && !field.state.meta.isValid;

  return (
    <Field data-invalid={isInvalid || undefined} className={className}>
      {label && (
        <FieldLabel
          htmlFor={id}
          className={props.required ? requiredMarkClass : undefined}
        >
          {label}
        </FieldLabel>
      )}
      <Input
        {...props}
        id={id}
        name={field.name}
        value={field.state.value}
        onChange={(event) => field.handleChange(event.target.value)}
        onBlur={field.handleBlur}
        aria-invalid={isInvalid || undefined}
        aria-describedby={description ? descriptionId : undefined}
      />
      {description && (
        <FieldDescription id={descriptionId}>{description}</FieldDescription>
      )}
      {isInvalid && <FieldError errors={field.state.meta.errors} />}
    </Field>
  );
}
