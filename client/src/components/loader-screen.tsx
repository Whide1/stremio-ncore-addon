import { Spinner } from '@client/components/ui/spinner';

export function LoaderScreen() {
  return (
    <div className="min-h-full flex items-center justify-center">
      <Spinner className="size-8" />
    </div>
  );
}
