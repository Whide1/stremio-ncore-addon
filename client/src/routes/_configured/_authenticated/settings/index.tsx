import { PageHeader, PageSection } from '@client/components/page';
import { UserRole } from '@client/shared/user';
import { createFileRoute } from '@tanstack/react-router';

import { ConfigSettings } from './-components/config-settings';
import { CreateNewUser } from './-components/create-new-user';
import { UserList, Users } from './-components/users';

export const Route = createFileRoute('/_configured/_authenticated/settings/')({
  component: RouteComponent,
});

function RouteComponent() {
  const { me } = Route.useRouteContext();
  const isAdmin = me.role === UserRole.ADMIN;

  if (!isAdmin) {
    return (
      <div className="flex flex-col">
        <PageHeader
          title="Settings"
          description="Your profile, password and addon token."
        />
        <PageSection
          title="Your account"
          description="Your language and resolutions decide which streams are listed first."
        >
          <UserList users={[me]} me={me} />
        </PageSection>
      </div>
    );
  }

  return (
    <div className="flex flex-col">
      <PageHeader
        title="Settings"
        description="Configure the addon and manage who can stream through it."
      />
      <PageSection
        title="Addon"
        description="Network addresses, the download target and automatic cleanup."
      >
        <ConfigSettings />
      </PageSection>
      <PageSection
        title="Users"
        description="Everyone who can stream through this addon. Each user has a personal addon URL and stream preferences."
        actions={<CreateNewUser />}
      >
        <Users me={me} />
      </PageSection>
    </div>
  );
}
