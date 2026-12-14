import { Badge } from '@client/components/ui/badge';
import { Button } from '@client/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@client/components/ui/dropdown-menu';
import { UserAvatar } from '@client/components/user-avatar';
import { languageOptions } from '@client/constants/languages';
import { resolutionOptions } from '@client/constants/resolutions';
import type { User } from '@client/integrations/api/types';
import { UserRole } from '@client/shared/user';
import {
  EllipsisIcon,
  KeyRoundIcon,
  LockIcon,
  PencilIcon,
  Trash2Icon,
} from 'lucide-react';
import { useState } from 'react';

import { ChangePasswordDialog } from './change-password-dialog';
import { DeleteUserDialog } from './delete-user-dialog';
import { EditUserDialog } from './edit-user-dialog';
import { TokenDialog } from './token-dialog';

type UserDialog = 'token' | 'edit' | 'change-password' | 'delete';

function describePreferences(user: User) {
  const language =
    languageOptions.find((option) => option.value === user.preferredLanguage)?.label ??
    user.preferredLanguage;
  const resolutions = resolutionOptions
    .filter((option) => user.preferredResolutions.includes(option.value))
    .map((option) => option.label);
  return [language, resolutions.join(', ')].filter(Boolean).join(' · ');
}

export function UserRow({ user, isMe }: { user: User; isMe: boolean }) {
  const [dialog, setDialog] = useState<UserDialog | null>(null);
  const dialogProps = (name: UserDialog) => ({
    open: dialog === name,
    onOpenChange: (open: boolean) => setDialog(open ? name : null),
  });

  return (
    <li className="flex items-center gap-3 px-4 py-3">
      <UserAvatar username={user.username} className="size-9" />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-sm font-medium">{user.username}</span>
          {isMe && <Badge variant="secondary">You</Badge>}
          {user.role === UserRole.ADMIN && <Badge variant="primary">Admin</Badge>}
        </div>
        <p className="truncate text-xs text-muted-foreground">
          {describePreferences(user)}
        </p>
      </div>

      {/* Not modal: a modal menu would fight the dialog it opens for focus. */}
      <DropdownMenu modal={false}>
        <DropdownMenuTrigger asChild>
          <Button
            size="icon-sm"
            variant="ghost"
            aria-label={`Actions for ${user.username}`}
          >
            <EllipsisIcon />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-48">
          <DropdownMenuItem onSelect={() => setDialog('token')}>
            <KeyRoundIcon aria-hidden="true" />
            Token
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => setDialog('edit')}>
            <PencilIcon aria-hidden="true" />
            Edit profile
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => setDialog('change-password')}>
            <LockIcon aria-hidden="true" />
            Change password
          </DropdownMenuItem>
          {!isMe && (
            <>
              <DropdownMenuSeparator />
              <DropdownMenuItem
                variant="destructive"
                onSelect={() => setDialog('delete')}
              >
                <Trash2Icon aria-hidden="true" />
                Delete user
              </DropdownMenuItem>
            </>
          )}
        </DropdownMenuContent>
      </DropdownMenu>

      <TokenDialog user={user} isMe={isMe} {...dialogProps('token')} />
      <EditUserDialog user={user} isMe={isMe} {...dialogProps('edit')} />
      <ChangePasswordDialog user={user} isMe={isMe} {...dialogProps('change-password')} />
      {!isMe && <DeleteUserDialog user={user} {...dialogProps('delete')} />}
    </li>
  );
}
