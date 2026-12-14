import { BrandMark } from '@client/components/brand';
import { cn } from '@client/lib/utils';
import type { ReactNode } from 'react';

/** The centred page used before the user is signed in: login and first-run setup. */
export function AuthShell({
  title,
  description,
  children,
  className,
}: {
  title: string;
  description: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <div className="relative flex min-h-dvh items-center justify-center overflow-hidden px-4 py-12">
      {/* A faint violet glow behind the form; purely decorative. */}
      <div
        aria-hidden="true"
        className="pointer-events-none absolute -top-48 left-1/2 h-96 w-[48rem] -translate-x-1/2 rounded-full bg-primary/20 blur-3xl"
      />
      <main className={cn('relative flex w-full max-w-sm flex-col gap-8', className)}>
        <div className="flex flex-col items-center gap-4 text-center">
          <BrandMark className="size-11" />
          <div className="flex flex-col gap-1.5">
            <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
            <p className="text-sm text-muted-foreground">{description}</p>
          </div>
        </div>
        {children}
      </main>
    </div>
  );
}
