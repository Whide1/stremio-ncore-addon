import { Button } from '@client/components/ui/button';
import { cn } from '@client/lib/utils';
import type { LucideIcon } from '@client/types/icons';
import { RotateCwIcon, TriangleAlertIcon } from 'lucide-react';
import type { ReactNode } from 'react';

/** A failed query: what failed, the server's message, and a way to retry. */
export function ErrorState({
  title,
  error,
  onRetry,
  isRetrying = false,
  className,
}: {
  title: string;
  error?: unknown;
  onRetry?: () => void;
  isRetrying?: boolean;
  className?: string;
}) {
  const message = error instanceof Error ? error.message : undefined;
  return (
    <div
      role="alert"
      className={cn(
        'flex flex-col items-center gap-3 rounded-xl border border-destructive/25 bg-destructive/10 px-6 py-10 text-center',
        className,
      )}
    >
      <TriangleAlertIcon className="size-6 text-destructive" aria-hidden="true" />
      <div className="flex flex-col gap-1">
        <p className="font-medium text-destructive">{title}</p>
        {message && (
          <p className="font-mono text-xs text-destructive break-all">{message}</p>
        )}
      </div>
      {onRetry && (
        <Button
          variant="destructive-soft"
          size="sm"
          onClick={onRetry}
          loading={isRetrying}
        >
          <RotateCwIcon aria-hidden="true" />
          Try again
        </Button>
      )}
    </div>
  );
}

export function EmptyState({
  icon: Icon,
  title,
  description,
  action,
  className,
}: {
  icon: LucideIcon;
  title: string;
  description?: ReactNode;
  action?: ReactNode;
  className?: string;
}) {
  return (
    <div
      className={cn(
        'flex flex-col items-center gap-3 rounded-xl border border-dashed border-border px-6 py-14 text-center',
        className,
      )}
    >
      <div className="flex size-11 items-center justify-center rounded-full bg-muted">
        <Icon className="size-5 text-muted-foreground" aria-hidden="true" />
      </div>
      <div className="flex flex-col gap-1">
        <p className="font-medium">{title}</p>
        {description && (
          <p className="text-sm text-muted-foreground max-w-sm">{description}</p>
        )}
      </div>
      {action}
    </div>
  );
}
