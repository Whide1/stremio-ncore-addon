import { Brand } from '@client/components/brand';
import { Link } from '@client/components/link';
import { Button } from '@client/components/ui/button';
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from '@client/components/ui/dropdown-menu';
import { UserAvatar } from '@client/components/user-avatar';
import type { User } from '@client/integrations/api/types';
import { cn } from '@client/lib/utils';
import { FileRouteTypes } from '@client/routeTree.gen';
import { UserRole } from '@client/shared/user';
import { useLocation } from '@tanstack/react-router';
import { ChevronDownIcon, LogOutIcon } from 'lucide-react';

import { useLogout } from '../logout-button';

interface NavigationItem {
  label: string;
  href: FileRouteTypes['to'];
}

const genericNavigationItems: NavigationItem[] = [
  { label: 'Account', href: '/account' },
  { label: 'Settings', href: '/settings' },
];
const adminNavigationItems: NavigationItem[] = [
  ...genericNavigationItems,
  { label: 'Torrents', href: '/torrents' },
];

export function Header({ user }: { user: Pick<User, 'username' | 'role'> }) {
  const isAdmin = user.role === UserRole.ADMIN;
  const navigationItems = isAdmin ? adminNavigationItems : genericNavigationItems;

  return (
    <header className="sticky top-0 z-40 border-b border-border bg-background/80 backdrop-blur-md">
      <div className="container flex h-14 items-center gap-4 sm:gap-8">
        <Link
          to="/account"
          aria-label="SNA, go to your account"
          className="rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring"
        >
          <Brand hideNameOnMobile />
        </Link>

        <nav aria-label="Main navigation" className="h-full">
          <ul className="flex h-full items-stretch">
            {navigationItems.map((item) => (
              <li key={item.href}>
                <HeaderLink item={item} />
              </li>
            ))}
          </ul>
        </nav>

        <UserMenu user={user} />
      </div>
    </header>
  );
}

function HeaderLink({ item }: { item: NavigationItem }) {
  const { pathname } = useLocation();
  const isActive = pathname === item.href || pathname.startsWith(`${item.href}/`);

  return (
    <Link
      to={item.href}
      aria-current={isActive ? 'page' : undefined}
      className={cn(
        'relative flex h-full items-center px-2.5 text-sm font-medium outline-none transition-colors sm:px-3',
        'focus-visible:after:bg-ring focus-visible:text-foreground',
        'after:absolute after:inset-x-2.5 after:-bottom-px after:h-0.5 after:rounded-full sm:after:inset-x-3',
        isActive
          ? 'text-foreground after:bg-primary'
          : 'text-muted-foreground hover:text-foreground',
      )}
    >
      {item.label}
    </Link>
  );
}

function UserMenu({ user }: { user: Pick<User, 'username' | 'role'> }) {
  const { logout, isPending } = useLogout();

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          className="ml-auto h-9 gap-1.5 px-1.5"
          aria-label={`Account menu for ${user.username}`}
        >
          <UserAvatar username={user.username} className="size-7" />
          <ChevronDownIcon
            className="size-3.5 text-muted-foreground"
            aria-hidden="true"
          />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuLabel className="flex flex-col gap-0.5 font-normal">
          <span className="truncate text-sm font-medium">{user.username}</span>
          <span className="text-xs text-muted-foreground">
            {user.role === UserRole.ADMIN ? 'Administrator' : 'User'}
          </span>
        </DropdownMenuLabel>
        <DropdownMenuSeparator />
        <DropdownMenuItem
          variant="destructive"
          disabled={isPending}
          onSelect={() => {
            void logout();
          }}
        >
          <LogOutIcon aria-hidden="true" />
          Sign out
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}
