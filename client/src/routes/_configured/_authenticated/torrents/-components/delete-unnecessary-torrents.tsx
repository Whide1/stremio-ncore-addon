import { ConfirmDialog } from '@client/components/confirm-dialog';
import { Button } from '@client/components/ui/button';
import { api, unwrap } from '@client/integrations/api';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { BrushCleaningIcon } from 'lucide-react';
import { useCallback, useState } from 'react';
import { toast } from 'sonner';

import { DeletionResultsModal } from './deletion-results-modal';

export function DeleteUnnecessaryTorrents({
  count,
  isTorbox = false,
}: {
  /** How many torrents the server reports as unnecessary. */
  count: number;
  /** The torrents are on TorBox: the cleanup deletes by the TorBox rules. */
  isTorbox?: boolean;
}) {
  const queryClient = useQueryClient();
  const deleteMutation = useMutation({
    mutationFn: async () => unwrap(await api.DELETE('/api/torrents/unnecessary')),
  });

  const [isOpen, setIsOpen] = useState(false);
  const { reset } = deleteMutation;
  const setOpen = useCallback(
    (open: boolean) => {
      setIsOpen(open);
      if (!open) {
        reset();
      }
    },
    [reset],
  );
  const close = useCallback(() => setOpen(false), [setOpen]);

  const deleteUnnecessaryTorrents = useCallback(async () => {
    try {
      const result = await deleteMutation.mutateAsync();
      if (result.failed.length === 0) {
        toast.success(
          `Deleted ${result.deleted.length} unnecessary ${result.deleted.length === 1 ? 'torrent' : 'torrents'}`,
        );
        close();
      }
    } catch (error) {
      toast.error('Could not delete the unnecessary torrents', {
        description: (error as Error).message,
      });
    } finally {
      queryClient.invalidateQueries({
        queryKey: [QueryKeys.TORRENTS, QueryKeys.UNNECESSARY_TORRENTS],
      });
    }
  }, [queryClient, deleteMutation, close]);

  const noun = count === 1 ? 'torrent' : 'torrents';

  return (
    <>
      <Button
        variant="outline"
        size="sm"
        onClick={() => setOpen(true)}
        disabled={count === 0 || deleteMutation.isPending}
      >
        <BrushCleaningIcon aria-hidden="true" />
        Clean up{count > 0 ? ` (${count})` : ''}
      </Button>

      <ConfirmDialog
        open={isOpen && deleteMutation.data === undefined}
        onOpenChange={setOpen}
        title={`Delete ${count} unnecessary ${noun}?`}
        description={
          isTorbox
            ? 'nCore no longer requires seeding them and nobody has played them for long enough, or they are queued and nobody asked for them. They are deleted from TorBox, with their files. This cannot be undone.'
            : 'nCore no longer requires seeding them and nobody has watched them in the last two hours. Their files are removed from this server. This cannot be undone.'
        }
        confirmLabel={`Delete ${noun}`}
        onConfirm={deleteUnnecessaryTorrents}
        isPending={deleteMutation.isPending}
      />

      <DeletionResultsModal result={deleteMutation.data ?? null} onClose={close} />
    </>
  );
}
