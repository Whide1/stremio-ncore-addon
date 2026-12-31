import { PageHeader } from '@client/components/page';
import { EmptyState, ErrorState } from '@client/components/states';
import { Card } from '@client/components/ui/card';
import { Skeleton } from '@client/components/ui/skeleton';
import {
  torrentsQueryOptions,
  unnecessaryTorrentsQueryOptions,
} from '@client/integrations/tanstack-query/queries/torrents';
import { cn } from '@client/lib/utils';
import { formatBytes } from '@client/shared/format-bytes';
import { useQuery } from '@tanstack/react-query';
import { createFileRoute } from '@tanstack/react-router';
import { HardDriveDownloadIcon } from 'lucide-react';
import { useMemo, type ReactNode } from 'react';

import { DeleteUnnecessaryTorrents } from './-components/delete-unnecessary-torrents';
import { TorrentRow } from './-components/torrent-row';

export const Route = createFileRoute('/_configured/_authenticated/torrents/')({
  component: RouteComponent,
});

const REFRESH_INTERVAL_MS = 5_000;
/** Listing them makes the server read nCore's pages; deleting refreshes the list at once. */
const UNNECESSARY_STALE_MS = 5 * 60_000;

function RouteComponent() {
  const query = useQuery({
    ...torrentsQueryOptions,
    refetchInterval: REFRESH_INTERVAL_MS,
  });
  const unnecessaryTorrentsQuery = useQuery({
    ...unnecessaryTorrentsQueryOptions,
    staleTime: UNNECESSARY_STALE_MS,
  });
  const unnecessaryInfoHashes = useMemo(
    () => new Set(unnecessaryTorrentsQuery.data?.map((torrent) => torrent.infoHash)),
    [unnecessaryTorrentsQuery.data],
  );

  const torrents = query.data;

  return (
    <div className="flex flex-col gap-6">
      <PageHeader
        title="Torrents"
        description={
          torrents ? (
            <LiveStatus updatedAt={query.dataUpdatedAt} isStale={query.isRefetchError} />
          ) : (
            'Everything the addon has downloaded to this server.'
          )
        }
        actions={
          torrents && (
            <DeleteUnnecessaryTorrents
              count={unnecessaryInfoHashes.size}
              isTorbox={torrents.some((torrent) => torrent.source === 'torbox')}
            />
          )
        }
      />

      {query.isPending ? (
        <TorrentsSkeleton />
      ) : query.isError && !torrents ? (
        <ErrorState
          title="Could not load the torrents"
          error={query.error}
          onRetry={() => query.refetch()}
          isRetrying={query.isFetching}
        />
      ) : torrents && torrents.length === 0 ? (
        <EmptyState
          icon={HardDriveDownloadIcon}
          title="No torrents yet"
          description="Torrents show up here once someone plays something through the addon in Stremio."
        />
      ) : (
        torrents && (
          <>
            <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
              <Stat label="Torrents" value={torrents.length} />
              <Stat
                label="On disk"
                value={formatBytes(
                  torrents.reduce((total, torrent) => total + torrent.downloaded, 0),
                  1,
                )}
              />
              <Stat
                label="Complete"
                value={`${torrents.filter((torrent) => torrent.progress === 1).length} / ${torrents.length}`}
              />
              <Stat
                label="Unnecessary"
                value={unnecessaryInfoHashes.size}
                tone={unnecessaryInfoHashes.size > 0 ? 'warning' : undefined}
              />
            </dl>

            <Card className="gap-0 overflow-hidden py-0">
              <ul aria-label="Torrents" className="divide-y divide-border">
                {torrents.map((torrent) => (
                  <TorrentRow
                    key={torrent.infoHash}
                    torrent={torrent}
                    isUnnecessary={unnecessaryInfoHashes.has(torrent.infoHash)}
                  />
                ))}
              </ul>
            </Card>
          </>
        )
      )}
    </div>
  );
}

/** When the list was last fetched; it refreshes itself, so this is not a live region. */
function LiveStatus({ updatedAt, isStale }: { updatedAt: number; isStale: boolean }) {
  const time = new Date(updatedAt).toLocaleTimeString();
  return (
    <span className="inline-flex items-center gap-2">
      <span
        aria-hidden="true"
        className={cn(
          'size-1.5 rounded-full',
          isStale ? 'bg-warning' : 'bg-success motion-safe:animate-pulse',
        )}
      />
      {isStale
        ? `Could not refresh. Showing the list from ${time}.`
        : `Refreshes every 5 seconds. Updated at ${time}.`}
    </span>
  );
}

function Stat({
  label,
  value,
  tone,
}: {
  label: string;
  value: ReactNode;
  tone?: 'warning';
}) {
  return (
    <Card className="gap-1 px-4 py-3">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd
        className={cn(
          'text-xl font-semibold tracking-tight tabular-nums',
          tone === 'warning' && 'text-warning',
        )}
      >
        {value}
      </dd>
    </Card>
  );
}

function TorrentsSkeleton() {
  return (
    <div className="flex flex-col gap-6" aria-label="Loading torrents">
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {Array.from({ length: 4 }).map((_, index) => (
          <Skeleton key={index} className="h-[66px] rounded-xl" />
        ))}
      </div>
      <Card className="gap-0 py-0">
        {Array.from({ length: 3 }).map((_, index) => (
          <div
            key={index}
            className="flex flex-col gap-3 border-b px-5 py-4 last:border-b-0"
          >
            <Skeleton className="h-4 w-2/3" />
            <Skeleton className="h-1.5 w-full max-w-md" />
            <Skeleton className="h-3 w-40" />
          </div>
        ))}
      </Card>
    </div>
  );
}
