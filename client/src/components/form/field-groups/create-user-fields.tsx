import { languageOptions } from '@client/constants/languages';
import { resolutionOptions } from '@client/constants/resolutions';
import { type CreateUserRequest } from '@client/shared/schemas/user';
import { Language } from '@client/shared/user';

import { withFieldGroup } from '../index';

export const createUserFormDefaultValues: CreateUserRequest = {
  username: '',
  password: '',
  preferredLanguage: '' as Language,
  preferredResolutions: [],
};

export const CreateUserFields = withFieldGroup({
  defaultValues: createUserFormDefaultValues,
  props: {},
  render: function UserFields({ group }) {
    return (
      <div className="grid gap-4 grid-cols-1 md:grid-cols-2">
        <group.AppField name="username">
          {(field) => <field.TextField required label="Username" />}
        </group.AppField>
        <group.AppField name="password">
          {(field) => <field.TextField required label="Password" type="password" />}
        </group.AppField>
        <group.AppField name="preferredLanguage">
          {(field) => (
            <field.SelectField required options={languageOptions} label="Language" />
          )}
        </group.AppField>
        <group.AppField name="preferredResolutions">
          {(field) => (
            <field.CheckboxGroupField
              required
              options={resolutionOptions}
              label="Resolutions"
              className="md:col-span-2"
            />
          )}
        </group.AppField>
      </div>
    );
  },
});
