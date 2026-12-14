import { Progress } from '@client/components/ui/progress';
import type { TorrentFileSummary, TorrentSummary } from '@client/integrations/api/types';
import { formatBytes } from '@client/shared/format-bytes';
import { formatPercent } from '@client/shared/format-percent';

export function TorrentFile({
  torrent,
  file,
}: {
  torrent: TorrentSummary;
  file: TorrentFileSummary;
}) {
  const labelId = `torrent-file-${torrent.infoHash}-${file.path}`;

  return (
    <li className="flex flex-col gap-2 px-3 py-2.5 sm:flex-row sm:items-center sm:gap-4">
      <span id={labelId} className="min-w-0 flex-1 text-xs break-all">
        {file.name}
      </span>
      <div className="flex shrink-0 items-center gap-3">
        <span className="w-16 text-right text-xs tabular-nums text-muted-foreground">
          {formatBytes(file.size, 1)}
        </span>
        <Progress
          aria-labelledby={labelId}
          className="h-1 w-24"
          value={file.progress * 100}
          indicatorClassName={file.progress === 1 ? 'bg-success' : undefined}
        />
        <span className="w-10 text-right text-xs tabular-nums text-muted-foreground">
          {formatPercent(file.progress)}
        </span>
      </div>
    </li>
  );
}
