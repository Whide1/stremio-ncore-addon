import { Toaster } from '@client/components/ui/sonner';
import { TooltipProvider } from '@client/components/ui/tooltip';
import type { PropsWithChildren } from 'react';

export const Provider = ({ children }: PropsWithChildren) => {
  return (
    <TooltipProvider delayDuration={500}>
      <Toaster
        position="top-right"
        richColors
        closeButton
        toastOptions={{ className: 'font-sans' }}
      />
      {children}
    </TooltipProvider>
  );
};
