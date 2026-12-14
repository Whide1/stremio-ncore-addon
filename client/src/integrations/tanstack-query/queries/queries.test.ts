import { configQueryOptions, isConfiguredQueryOptions } from './config';
import { meOrNullQueryOptions } from './me';
import { torrentsQueryOptions, unnecessaryTorrentsQueryOptions } from './torrents';
import { usersQueryOptions } from './users';

type Route = `${'GET' | 'POST' | 'PUT' | 'DELETE'} ${string}`;

// Stubs fetch with one response per "METHOD /path" and records each request.
function stubFetch(responses: Partial<Record<Route, () => Response>>) {
  const requests: Request[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (request: Request) => {
      requests.push(request);
      const route = `${request.method} ${new URL(request.url).pathname}` as Route;
      const response = responses[route];
      if (!response) {
        throw new Error(`Unexpected request: ${route}`);
      }
      return response();
    }),
  );
  return requests;
}

function routesOf(requests: Request[]) {
  return requests.map((request) => `${request.method} ${new URL(request.url).pathname}`);
}

describe('TanStack query options', () => {
  const context = { signal: new AbortController().signal } as never;

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('should fetch configuration and configured state', async () => {
    const requests = stubFetch({
      'GET /api/config': () => Response.json({ value: true }),
      'GET /api/config/is-configured': () => Response.json({ isConfigured: true }),
    });

    await expect(configQueryOptions.queryFn?.(context)).resolves.toEqual({ value: true });
    await expect(isConfiguredQueryOptions.queryFn?.(context)).resolves.toBe(true);
    expect(routesOf(requests)).toEqual([
      'GET /api/config',
      'GET /api/config/is-configured',
    ]);
  });

  it('should fetch users and torrents', async () => {
    const requests = stubFetch({
      'GET /api/users': () => Response.json([{ id: 1 }]),
      'GET /api/torrents': () => Response.json([{ id: 'torrent' }]),
      'GET /api/torrents/unnecessary': () =>
        Response.json([{ id: 'unnecessary-torrent' }]),
    });

    await expect(usersQueryOptions.queryFn?.(context)).resolves.toEqual([{ id: 1 }]);
    await expect(torrentsQueryOptions.queryFn?.(context)).resolves.toEqual([
      { id: 'torrent' },
    ]);
    await expect(unnecessaryTorrentsQueryOptions.queryFn?.(context)).resolves.toEqual([
      { id: 'unnecessary-torrent' },
    ]);
    expect(routesOf(requests)).toEqual([
      'GET /api/users',
      'GET /api/torrents',
      'GET /api/torrents/unnecessary',
    ]);
  });

  it('should fetch the current user with the abort signal', async () => {
    const requests = stubFetch({
      'GET /api/users/me': () => Response.json({ id: 1, username: 'admin' }),
    });
    const controller = new AbortController();

    await expect(
      meOrNullQueryOptions.queryFn?.({ signal: controller.signal } as never),
    ).resolves.toEqual({ id: 1, username: 'admin' });
    expect(routesOf(requests)).toEqual(['GET /api/users/me']);
    controller.abort();
    expect(requests[0].signal.aborted).toBe(true);
  });

  it('should return null for an unauthenticated user', async () => {
    stubFetch({ 'GET /api/users/me': () => new Response(null, { status: 401 }) });

    await expect(meOrNullQueryOptions.queryFn?.(context)).resolves.toBeNull();
  });

  it('should reject failed user and torrent requests', async () => {
    stubFetch({
      'GET /api/users/me': () => new Response(null, { status: 500 }),
      'GET /api/users': () => new Response('failed', { status: 500 }),
      'GET /api/torrents': () => new Response('failed', { status: 500 }),
      'GET /api/torrents/unnecessary': () =>
        new Response('failed unnecessary', { status: 500 }),
    });

    await expect(meOrNullQueryOptions.queryFn?.(context)).rejects.toThrow(
      'Failed to fetch user profile',
    );
    await expect(usersQueryOptions.queryFn?.(context)).rejects.toThrow(
      'Failed to fetch users',
    );
    await expect(torrentsQueryOptions.queryFn?.(context)).rejects.toThrow('failed');
    await expect(unnecessaryTorrentsQueryOptions.queryFn?.(context)).rejects.toThrow(
      'failed unnecessary',
    );
  });
});
