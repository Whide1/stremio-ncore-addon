import { render } from '@client/test-utils/render';

import { AddonUrl } from './addon-url';
import { Text } from './text';

describe('basic client components', () => {
  it('should render text with the requested element and variant', async () => {
    const screen = await render(
      <Text as="h1" variant="heading-lg" data-testid="heading">
        Example heading
      </Text>,
    );

    const heading = screen.getByTestId('heading');
    expect(heading.element().tagName).toBe('H1');
    expect(heading).toHaveTextContent('Example heading');
  });

  it('should render the addon URL and its install links', async () => {
    const url = 'https://addon.example/manifest.json?token=test value';
    const screen = await render(<AddonUrl url={url} label="Addon URL" />);

    expect(screen.getByRole('group', { name: 'Addon URL' })).toBeVisible();
    expect(screen.getByText(url)).toBeVisible();
    expect(screen.getByRole('link', { name: 'Stremio App' })).toHaveAttribute(
      'href',
      'stremio://addon.example/manifest.json?token=test value',
    );
    expect(screen.getByRole('link', { name: /Stremio Web/ })).toHaveAttribute(
      'href',
      `https://web.stremio.com/#/addons?addon=${encodeURIComponent(url)}`,
    );
  });
});
