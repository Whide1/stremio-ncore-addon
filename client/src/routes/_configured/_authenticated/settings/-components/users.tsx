import { ErrorState } from '@client/components/states';
import { Card } from '@client/components/ui/card';
import { Skeleton } from '@client/components/ui/skeleton';
import type { User } from '@client/integrations/api/types';
import { usersQueryOptions } from '@client/integrations/tanstack-query/queries/users';
import { useQuery } from '@tanstack/react-query';

import { UserRow } from './user-row/user-row';

export function UserList({ users, me }: { users: User[]; me: User }) {
  return (
    <Card className="gap-0 overflow-hidden py-0">
      <ul className="divide-y divide-border">
        {users.map((user) => (
          <UserRow key={user.id} user={user} isMe={user.id === me.id} />
        ))}
      </ul>
    </Card>
  );
}

export function Users({ me }: { me: User }) {
  const query = useQuery(usersQueryOptions);

  if (query.isPending) {
    return (
      <Card className="gap-0 py-0" aria-label="Loading users">
        {Array.from({ length: 2 }).map((_, index) => (
          <div
            key={index}
            className="flex items-center gap-3 border-b px-4 py-3 last:border-b-0"
          >
            <Skeleton className="size-9 rounded-full" />
            <div className="flex flex-col gap-1.5">
              <Skeleton className="h-3.5 w-28" />
              <Skeleton className="h-3 w-40" />
            </div>
          </div>
        ))}
      </Card>
    );
  }

  if (query.isError) {
    return (
      <ErrorState
        title="Could not load the users"
        error={query.error}
        onRetry={() => query.refetch()}
        isRetrying={query.isFetching}
      />
    );
  }

  return <UserList users={query.data} me={me} />;
}
