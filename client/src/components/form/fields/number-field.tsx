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

type NumberFieldProps = Omit<
  ComponentProps<typeof Input>,
  'name' | 'value' | 'onChange' | 'onBlur' | 'id' | 'type'
> & {
  label?: ReactNode;
  description?: ReactNode;
};

/** A whole-number input. An empty box is held as NaN, which the schema rejects. */
export function NumberField({
  label,
  description,
  className,
  ...props
}: NumberFieldProps) {
  const field = useFieldContext<number>();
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
        inputMode="numeric"
        step={1}
        {...props}
        type="number"
        id={id}
        name={field.name}
        value={Number.isNaN(field.state.value) ? '' : field.state.value}
        onChange={(event) =>
          field.handleChange(
            event.target.value === '' ? Number.NaN : Number(event.target.value),
          )
        }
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
