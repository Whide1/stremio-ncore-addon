import '@client/styles.css';
import * as TanStackQueryProvider from '@client/integrations/tanstack-query/root-provider';
import * as UiProvider from '@client/integrations/ui/root-provider';
import { render as testRender } from 'vitest-browser-react';

const TanStackQueryProviderContext = TanStackQueryProvider.getContext();

export function render(component: React.ReactElement) {
  return testRender(
    <TanStackQueryProvider.Provider {...TanStackQueryProviderContext}>
      <UiProvider.Provider>{component}</UiProvider.Provider>
    </TanStackQueryProvider.Provider>,
  );
}
