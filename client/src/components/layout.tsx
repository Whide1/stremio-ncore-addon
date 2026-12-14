import type { User } from '@client/integrations/api/types';
import type { PropsWithChildren } from 'react';

import { Header } from './header/header';

interface LayoutProps extends PropsWithChildren {
  user: Pick<User, 'username' | 'role'>;
}

export function Layout({ children, user }: LayoutProps) {
  return (
    <div className="flex min-h-dvh flex-col">
      <a
        href="#main"
        className="sr-only focus:not-sr-only focus:fixed focus:top-3 focus:left-3 focus:z-50 focus:rounded-md focus:bg-primary focus:px-3 focus:py-2 focus:text-sm focus:text-primary-foreground"
      >
        Skip to content
      </a>
      <Header user={user} />
      <main id="main" tabIndex={-1} className="container flex-1 pt-10 pb-20 outline-none">
        {children}
      </main>
    </div>
  );
}
