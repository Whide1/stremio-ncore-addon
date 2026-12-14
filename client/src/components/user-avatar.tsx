import { Avatar, AvatarFallback } from '@client/components/ui/avatar';
import { cn } from '@client/lib/utils';

export function UserAvatar({
  username,
  className,
}: {
  username: string;
  className?: string;
}) {
  return (
    <Avatar className={cn('size-8', className)} aria-hidden="true">
      <AvatarFallback className="bg-primary/15 text-xs font-semibold text-link">
        {username.slice(0, 2).toUpperCase()}
      </AvatarFallback>
    </Avatar>
  );
}
