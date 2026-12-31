import { ConfirmDialog } from '@client/components/confirm-dialog';
import { Badge } from '@client/components/ui/badge';
import { Button } from '@client/components/ui/button';
import { Progress } from '@client/components/ui/progress';
import { api, unwrap } from '@client/integrations/api';
import type { TorrentSummary } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { cn } from '@client/lib/utils';
import { formatBytes } from '@client/shared/format-bytes';
import { formatLastPlayed } from '@client/shared/format-last-played';
import { formatPercent } from '@client/shared/format-percent';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { ChevronDownIcon, Trash2Icon } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { toast } from 'sonner';

import { TorrentFile } from './torrent-file';

const stateBadges = {
  queued: { label: 'Queued', variant: 'warning' },
  downloading: { label: 'Downloading', variant: 'primary' },
  seeding: { label: 'Seeding', variant: 'success' },
  paused: { label: 'Seeding paused', variant: 'warning' },
  finished: { label: 'Finished', variant: 'secondary' },
  failed: { label: 'Failed', variant: 'destructive' },
} as const;

export function TorrentRow({
  torrent,
  isUnnecessary = false,
}: {
  torrent: TorrentSummary;
  isUnnecessary?: boolean;
}) {
  const nameId = `torrent-name-${torrent.infoHash}`;
  const filesId = `torrent-files-${torrent.infoHash}`;
  const [isOpen, setIsOpen] = useState(false);
  const [isConfirmingDelete, setIsConfirmingDelete] = useState(false);
  const queryClient = useQueryClient();
  const { mutateAsync, isPending } = useMutation({
    mutationFn: async () => {
      unwrap(
        await api.DELETE('/api/torrents/{infoHash}', {
          params: { path: { infoHash: torrent.infoHash } },
        }),
      );
    },
  });

  const handleDelete = async () => {
    try {
      await mutateAsync();
      await queryClient.refetchQueries({ queryKey: [QueryKeys.TORRENTS] });
      toast.success('Torrent deleted', { description: torrent.name });
      setIsConfirmingDelete(false);
    } catch (error) {
      toast.error('Could not delete the torrent', {
        description: (error as Error).message,
        duration: 10_000,
      });
    }
  };

  const isTorbox = torrent.source === 'torbox';
  const isComplete = torrent.progress === 1;
  const stateBadge = isTorbox && torrent.state ? stateBadges[torrent.state] : null;
  const isQueued = torrent.state === 'queued';
  const lastPlayed = isTorbox
    ? formatLastPlayed(torrent.lastVideoId, torrent.lastPlayedAt)
    : null;
  const viewers = torrent.viewers.map((viewer) => viewer.username);

  return (
    <li aria-labelledby={nameId} className="px-4 py-4 sm:px-5">
      <div className="flex items-start gap-3">
        <div className="flex min-w-0 flex-1 flex-col gap-2.5">
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
            <h3 id={nameId} className="text-sm font-medium break-all">
              {torrent.name}
            </h3>
            {isTorbox && <Badge variant="primary">TorBox</Badge>}
            {stateBadge && <Badge variant={stateBadge.variant}>{stateBadge.label}</Badge>}
            {isUnnecessary && <Badge variant="warning">Unnecessary</Badge>}
          </div>

          <div className="flex items-center gap-3">
            <Progress
              aria-labelledby={nameId}
              className="h-1.5 max-w-md"
              value={torrent.progress * 100}
              indicatorClassName={isComplete ? 'bg-success' : undefined}
            />
            <span
              className={cn(
                'w-11 shrink-0 text-right text-xs font-medium tabular-nums',
                isComplete ? 'text-success' : 'text-muted-foreground',
              )}
            >
              {formatPercent(torrent.progress)}
            </span>
          </div>

          {/* Each separator travels with the item after it, so a wrap never strands one. */}
          <p className="flex flex-wrap gap-x-2 gap-y-1 text-xs text-muted-foreground">
            <span className="tabular-nums">
              {isComplete
                ? formatBytes(torrent.size)
                : `${formatBytes(torrent.downloaded)} of ${formatBytes(torrent.size)}`}
            </span>
            <MetaItem>
              {torrent.files.length} {torrent.files.length === 1 ? 'file' : 'files'}
            </MetaItem>
            {lastPlayed && <MetaItem>Last played {lastPlayed}</MetaItem>}
            {viewers.length > 0 && <MetaItem>Watched by {viewers.join(', ')}</MetaItem>}
          </p>
        </div>

        <div className="flex shrink-0 items-center gap-1">
          <Button
            variant="ghost"
            size="icon-sm"
            onClick={() => setIsOpen((open) => !open)}
            aria-expanded={isOpen}
            aria-controls={filesId}
            aria-label={isOpen ? 'Hide files' : 'Show files'}
          >
            <ChevronDownIcon
              className={cn('transition-transform duration-200', isOpen && 'rotate-180')}
            />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            className="text-muted-foreground hover:bg-destructive/10 hover:text-destructive"
            onClick={() => setIsConfirmingDelete(true)}
            aria-label="Delete torrent"
          >
            <Trash2Icon />
          </Button>
        </div>
      </div>

      {isOpen && (
        <ul
          id={filesId}
          aria-label="Files"
          className="mt-4 divide-y divide-border rounded-lg border border-border bg-background/50"
        >
          {torrent.files.map((file) => (
            <TorrentFile key={file.path} torrent={torrent} file={file} />
          ))}
        </ul>
      )}

      <ConfirmDialog
        open={isConfirmingDelete}
        onOpenChange={setIsConfirmingDelete}
        title="Delete this torrent?"
        description={
          !isTorbox
            ? 'Its downloaded files are removed from this server and it stops seeding. This cannot be undone.'
            : isQueued
              ? 'It is only removed from the TorBox queue. Nothing was downloaded yet. This cannot be undone.'
              : "It is deleted from TorBox right away, with its files, ignoring the seeding rules. If nCore still lists it as owing seeding, this can cause a hit'n'run on nCore. This cannot be undone."
        }
        confirmLabel="Delete torrent"
        onConfirm={handleDelete}
        isPending={isPending}
      >
        <p className="rounded-lg border border-border bg-background/60 px-3 py-2 font-mono text-xs break-all text-muted-foreground">
          {torrent.name}
        </p>
      </ConfirmDialog>
    </li>
  );
}

function MetaItem({ children }: { children: ReactNode }) {
  return (
    <span>
      <span aria-hidden="true" className="mr-2">
        ·
      </span>
      {children}
    </span>
  );
}
