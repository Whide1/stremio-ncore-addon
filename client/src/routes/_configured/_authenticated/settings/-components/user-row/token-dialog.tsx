import { CopyToClipboard } from '@client/components/copy-to-clipboard';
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
import { api, unwrap } from '@client/integrations/api';
import type { User } from '@client/integrations/api/types';
import { QueryKeys } from '@client/integrations/tanstack-query/keys';
import { useMutation, useQueryClient } from '@tanstack/react-query';
import { RotateCwIcon, TriangleAlertIcon } from 'lucide-react';
import { useState } from 'react';
import { toast } from 'sonner';

export function TokenDialog({
  user,
  isMe,
  open,
  onOpenChange,
}: {
  user: User;
  isMe: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const queryClient = useQueryClient();
  // Rotating takes a second, explicit step inside the dialog.
  const [isConfirming, setIsConfirming] = useState(false);

  const { mutateAsync, isPending } = useMutation({
    mutationFn: async () => {
      unwrap(
        await api.PUT('/api/users/{userId}/token', {
          params: { path: { userId: user.id } },
        }),
      );
    },
  });

  const setOpen = (next: boolean) => {
    if (isPending) {
      return;
    }
    if (!next) {
      setIsConfirming(false);
    }
    onOpenChange(next);
  };

  const rotateToken = async () => {
    try {
      await mutateAsync();
      toast.success('Token rotated', {
        description: isMe
          ? 'Remove the addon from Stremio and add it again with your new URL.'
          : `${user.username} needs to re-add the addon in Stremio.`,
      });
      await queryClient.invalidateQueries({ queryKey: [QueryKeys.USERS] });
      if (isMe) {
        await queryClient.invalidateQueries({ queryKey: [QueryKeys.ME] });
      }
      await queryClient.refetchQueries();
      setIsConfirming(false);
    } catch (error) {
      toast.error(
        isMe
          ? 'Could not rotate your token'
          : `Could not rotate ${user.username}'s token`,
        { description: (error as Error).message },
      );
    }
  };

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogContent showCloseButton={!isPending}>
        <DialogHeader>
          <DialogTitle>{isMe ? 'Your token' : `${user.username}'s token`}</DialogTitle>
          <DialogDescription>
            The token authenticates the addon in Stremio. It is part of the addon URL, so
            anyone who has it can stream as {isMe ? 'you' : user.username}.
          </DialogDescription>
        </DialogHeader>

        <div className="flex items-start gap-2 rounded-lg border border-border bg-background/60 py-2 pr-2 pl-3">
          <code
            aria-label="Token"
            className="min-w-0 flex-1 py-1 font-mono text-xs leading-5 break-all text-muted-foreground select-all"
          >
            {user.token}
          </code>
          <CopyToClipboard text={user.token} />
        </div>

        {isConfirming && (
          <Alert variant="warning">
            <TriangleAlertIcon />
            <AlertTitle>Rotate this token?</AlertTitle>
            <AlertDescription>
              The current addon URL stops working on every device.{' '}
              {isMe ? 'You' : user.username} will need to remove the addon from Stremio
              and add it again.
            </AlertDescription>
          </Alert>
        )}

        <DialogFooter>
          {isConfirming ? (
            <>
              <Button
                variant="outline"
                onClick={() => setIsConfirming(false)}
                disabled={isPending}
              >
                Cancel
              </Button>
              <Button variant="destructive" onClick={rotateToken} loading={isPending}>
                Rotate token
              </Button>
            </>
          ) : (
            <>
              <Button variant="destructive-soft" onClick={() => setIsConfirming(true)}>
                <RotateCwIcon aria-hidden="true" />
                Rotate token
              </Button>
              <Button variant="outline" onClick={() => setOpen(false)}>
                Done
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
