import { Checkbox } from '@client/components/ui/checkbox';
import {
  Field,
  FieldError,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from '@client/components/ui/field';
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@client/components/ui/select';
import { cn } from '@client/lib/utils';
import { useId, type ReactNode } from 'react';

import { useFieldContext } from '../index';
import { requiredMarkClass } from './required-mark';

export interface SelectOption<TValue extends string> {
  label: string;
  value: TValue;
}

interface OptionsFieldProps<TValue extends string> {
  label?: ReactNode;
  options: SelectOption<TValue>[];
  required?: boolean;
  className?: string;
}

export function SelectField<TValue extends string = string>({
  options,
  label,
  required,
  className,
  placeholder = 'Select an option',
}: OptionsFieldProps<TValue> & { placeholder?: string }) {
  const field = useFieldContext<TValue>();
  const id = useId();
  const isInvalid = field.state.meta.isDirty && !field.state.meta.isValid;

  return (
    <Field data-invalid={isInvalid || undefined} className={className}>
      {label && (
        <FieldLabel htmlFor={id} className={required ? requiredMarkClass : undefined}>
          {label}
        </FieldLabel>
      )}
      <Select
        name={field.name}
        required={required}
        // An empty string shows the placeholder.
        value={field.state.value ?? ''}
        onValueChange={(value) => field.handleChange(value as TValue)}
        onOpenChange={(isOpen) => {
          if (!isOpen) {
            field.handleBlur();
          }
        }}
      >
        <SelectTrigger id={id} className="w-full" aria-invalid={isInvalid || undefined}>
          <SelectValue placeholder={placeholder} />
        </SelectTrigger>
        <SelectContent position="popper">
          {options.map((option) => (
            <SelectItem key={option.value} value={option.value}>
              {option.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      {isInvalid && <FieldError errors={field.state.meta.errors} />}
    </Field>
  );
}

/** A multiple choice field: one checkbox per option, values kept in option order. */
export function CheckboxGroupField<TValue extends string = string>({
  options,
  label,
  required,
  className,
}: OptionsFieldProps<TValue>) {
  const field = useFieldContext<TValue[]>();
  const id = useId();
  const selected = new Set(Array.isArray(field.state.value) ? field.state.value : []);
  const isInvalid = field.state.meta.isDirty && !field.state.meta.isValid;

  const toggle = (value: TValue, isChecked: boolean) => {
    if (isChecked) {
      selected.add(value);
    } else {
      selected.delete(value);
    }
    field.handleChange(
      options.filter((option) => selected.has(option.value)).map(({ value }) => value),
    );
  };

  return (
    <FieldSet data-invalid={isInvalid || undefined} className={className}>
      {label && (
        <FieldLegend
          variant="label"
          className={cn('mb-0 flex gap-2', required && requiredMarkClass)}
        >
          {label}
        </FieldLegend>
      )}
      <div data-slot="checkbox-group" className="flex flex-wrap gap-x-5 gap-y-3">
        {options.map((option) => {
          const optionId = `${id}-${option.value}`;
          return (
            <Field key={option.value} orientation="horizontal" className="w-auto gap-2">
              <Checkbox
                id={optionId}
                checked={selected.has(option.value)}
                onCheckedChange={(checked) => toggle(option.value, checked === true)}
                onBlur={field.handleBlur}
                aria-invalid={isInvalid || undefined}
              />
              <FieldLabel htmlFor={optionId} className="font-normal">
                {option.label}
              </FieldLabel>
            </Field>
          );
        })}
      </div>
      {isInvalid && <FieldError errors={field.state.meta.errors} />}
    </FieldSet>
  );
}
