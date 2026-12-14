import { Text } from '@client/components/text';
import { Alert, AlertDescription, AlertTitle } from '@client/components/ui/alert';
import { Button } from '@client/components/ui/button';
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@client/components/ui/dialog';
import type { DeleteUnnecessaryTorrentsResponse } from '@client/integrations/api/types';
import { CircleCheckIcon, OctagonXIcon } from 'lucide-react';

export function DeletionResultsModal({
  result,
  onClose,
}: {
  result: DeleteUnnecessaryTorrentsResponse | null;
  onClose: () => void;
}) {
  return (
    <Dialog
      open={result !== null}
      onOpenChange={(isOpen) => {
        if (!isOpen) {
          onClose();
        }
      }}
    >
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>Deletion results</DialogTitle>
          {result && (
            <DialogDescription>
              {result.deleted.length} torrents successfully deleted,{' '}
              {result.failed.length} deletions failed.
            </DialogDescription>
          )}
        </DialogHeader>
        {result && (
          <div className="max-h-80 overflow-y-auto pr-1 flex flex-col gap-3">
            {result.failed.map(({ torrent, error }) => (
              <Alert key={torrent.infoHash} variant="destructive">
                <OctagonXIcon />
                <AlertTitle>Failed to delete torrent</AlertTitle>
                <AlertDescription>
                  <Text as="p" variant="caption" className="break-all">
                    <span className="font-bold">Name:</span> {torrent.name}
                  </Text>
                  <Text as="p" variant="caption">
                    <span className="font-bold">Error:</span>{' '}
                    <span className="font-mono">{error.message}</span>
                  </Text>
                </AlertDescription>
              </Alert>
            ))}
            {result.deleted.map((torrent) => (
              <Alert key={torrent.infoHash} variant="success">
                <CircleCheckIcon />
                <AlertTitle>Successfully deleted torrent</AlertTitle>
                <AlertDescription>
                  <Text as="p" variant="caption" className="break-all">
                    <span className="font-bold">Name:</span> {torrent.name}
                  </Text>
                </AlertDescription>
              </Alert>
            ))}
          </div>
        )}
        <DialogFooter>
          <Button onClick={onClose}>Close</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
