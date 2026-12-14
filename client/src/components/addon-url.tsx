import { buttonVariants } from '@client/components/ui/button';
import { Card } from '@client/components/ui/card';
import type { LucideIcon } from '@client/types/icons';
import { ExternalLinkIcon, PlayIcon } from 'lucide-react';
import { useId } from 'react';

import { CopyToClipboard } from './copy-to-clipboard/index';

export function AddonUrl({
  url,
  label,
  description,
  icon: Icon,
}: {
  url: string;
  label: string;
  description?: string;
  icon?: LucideIcon;
}) {
  const labelId = useId();

  const addOnWebUrl = `https://web.stremio.com/#/addons?addon=${encodeURIComponent(url)}`;
  const addInAppUrl = url.replace(/^https?:\/\//, 'stremio://');

  return (
    <Card className="gap-4 p-5" aria-labelledby={labelId} role="group">
      <div className="flex items-start gap-3">
        {Icon && (
          <div className="flex size-9 shrink-0 items-center justify-center rounded-lg bg-primary/15">
            <Icon className="size-4 text-link" aria-hidden="true" />
          </div>
        )}
        <div className="flex flex-col gap-0.5">
          <h2 id={labelId} className="text-sm font-semibold">
            {label}
          </h2>
          {description && <p className="text-sm text-muted-foreground">{description}</p>}
        </div>
      </div>

      <div className="flex items-start gap-2 rounded-lg border border-border bg-background/60 py-2 pr-2 pl-3">
        <code
          aria-labelledby={labelId}
          className="min-w-0 flex-1 py-1 font-mono text-xs leading-5 break-all text-muted-foreground select-all"
        >
          {url}
        </code>
        <CopyToClipboard text={url} />
      </div>

      <div className="flex flex-wrap gap-2">
        <a className={buttonVariants({ size: 'sm' })} href={addInAppUrl}>
          <PlayIcon aria-hidden="true" />
          Stremio App
        </a>
        <a
          className={buttonVariants({ variant: 'outline', size: 'sm' })}
          href={addOnWebUrl}
          target="_blank"
          rel="noreferrer"
        >
          Stremio Web
          <ExternalLinkIcon aria-hidden="true" />
          <span className="sr-only">(opens in a new tab)</span>
        </a>
      </div>
    </Card>
  );
}
