vi.mock('@tanstack/react-router', () => ({
  useLocation: () => ({ pathname: '/account' }),
}));

vi.mock('@client/components/link', () => ({
  // Map `to` onto `href`: an anchor without one has no link role.
  Link: ({ to, ...props }: React.ComponentProps<'a'> & { to: string }) => (
    <a href={to} {...props} />
  ),
}));

const logout = vi.fn();
vi.mock('./logout-button', () => ({
  useLogout: () => ({ logout, isPending: false }),
}));

import { UserRole } from '@client/shared/user';
import { render } from '@client/test-utils/render';

import { Header } from './header/header';

describe('Header', () => {
  it('should render regular user navigation', async () => {
    const screen = await render(
      <Header user={{ username: 'anna', role: UserRole.USER }} />,
    );

    expect(screen.getByRole('link', { name: 'Account' })).toBeVisible();
    expect(screen.getByRole('link', { name: 'Settings' })).toBeVisible();
    expect(screen.getByRole('link', { name: 'Torrents' }).query()).toBeNull();
  });

  it('should include torrent navigation for administrators', async () => {
    const screen = await render(
      <Header user={{ username: 'david', role: UserRole.ADMIN }} />,
    );

    expect(screen.getByRole('link', { name: 'Torrents' })).toBeVisible();
  });

  it('should mark the current page', async () => {
    const screen = await render(
      <Header user={{ username: 'anna', role: UserRole.USER }} />,
    );

    expect(screen.getByRole('link', { name: 'Account' })).toHaveAttribute(
      'aria-current',
      'page',
    );
  });

  it('should sign out from the account menu', async () => {
    const screen = await render(
      <Header user={{ username: 'anna', role: UserRole.USER }} />,
    );

    await screen.getByRole('button', { name: 'Account menu for anna' }).click();
    await screen.getByRole('menuitem', { name: 'Sign out' }).click();

    expect(logout).toHaveBeenCalledOnce();
  });
});
