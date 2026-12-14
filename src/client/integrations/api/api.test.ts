import { api, manifestUrl, unwrap } from '.';

// The UI has always shown a failed request's raw body text, so unwrap must
// reproduce it exactly. These are the exact error bodies the TS server sends
// (Hono's c.json is JSON.stringify, so the JSON is compact).
const duplicateUsernameBody = '{"success":false,"message":"Username is already taken."}';
const deleteAdminBody = '{"message":"Cannot delete an admin user."}';

function stubFetch(response: Response) {
  const fetch = vi.fn(async (_request: Request) => response.clone());
  vi.stubGlobal('fetch', fetch);
  return fetch;
}

async function unwrapMessage(result: Parameters<typeof unwrap>[0]): Promise<string> {
  try {
    unwrap(result);
  } catch (error) {
    return (error as Error).message;
  }
  throw new Error('unwrap did not throw');
}

describe('api client', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('should return the parsed JSON body on 200', async () => {
    stubFetch(Response.json({ isConfigured: true }));

    const data = unwrap(await api.GET('/api/config/is-configured'));

    expect(data).toEqual({ isConfigured: true });
  });

  it('should return undefined for an empty 2xx body', async () => {
    stubFetch(new Response(null, { status: 200 }));

    const data = unwrap(
      await api.POST('/api/login', { body: { username: 'a', password: 'b' } }),
    );

    expect(data).toBeUndefined();
  });

  it('should show the duplicate username JSON error exactly as the server sent it', async () => {
    const response = new Response(duplicateUsernameBody, {
      status: 400,
      headers: { 'Content-Type': 'application/json' },
    });
    stubFetch(response);

    const message = await unwrapMessage(
      await api.POST('/api/users', {
        body: {
          username: 'taken',
          password: 'secret',
          preferredLanguage: 'en',
          preferredResolutions: ['720P'],
        },
      }),
    );

    expect(message).toBe(duplicateUsernameBody);
    expect(message).toBe(await response.text());
  });

  it("should show the Go server's duplicate username body as the TS server's text", async () => {
    // Go's json.Encoder ends the body with a newline; the shown text must
    // still be the TS server's, field order included.
    stubFetch(
      new Response(`${duplicateUsernameBody}\n`, {
        status: 400,
        headers: { 'Content-Type': 'application/json' },
      }),
    );

    const message = await unwrapMessage(
      await api.POST('/api/users', {
        body: {
          username: 'taken',
          password: 'secret',
          preferredLanguage: 'en',
          preferredResolutions: ['720P'],
        },
      }),
    );

    expect(message).toBe('{"success":false,"message":"Username is already taken."}');
  });

  it('should show the delete-admin JSON error exactly as the server sent it', async () => {
    const response = new Response(deleteAdminBody, {
      status: 400,
      headers: { 'Content-Type': 'application/json' },
    });
    stubFetch(response);

    const message = await unwrapMessage(
      await api.DELETE('/api/users/{userId}', { params: { path: { userId: 1 } } }),
    );

    expect(message).toBe(deleteAdminBody);
    expect(message).toBe(await response.text());
  });

  it('should throw a plain-text error body as-is', async () => {
    const response = new Response('Invalid username or password', {
      status: 401,
      headers: { 'Content-Type': 'text/plain' },
    });
    stubFetch(response);

    const message = await unwrapMessage(
      await api.POST('/api/login', { body: { username: 'a', password: 'b' } }),
    );

    expect(message).toBe('Invalid username or password');
    expect(message).toBe(await response.text());
  });

  it('should throw an empty message for an empty error body', async () => {
    stubFetch(new Response(null, { status: 500 }));

    const message = await unwrapMessage(await api.GET('/api/torrents'));

    expect(message).toBe('');
  });

  it('should throw an empty message when the error body has Content-Length 0', async () => {
    stubFetch(new Response('', { status: 401, headers: { 'Content-Length': '0' } }));

    const message = await unwrapMessage(await api.GET('/api/users'));

    expect(message).toBe('');
  });

  it('should fall back to the status when the error body cannot be read', async () => {
    const unreadable = new ReadableStream({
      start(controller) {
        controller.error(new Error('read failed'));
      },
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(unreadable, { status: 503 })),
    );

    const message = await unwrapMessage(await api.GET('/api/torrents'));

    expect(message).toBe('HTTP error. Status: 503');
  });

  it('should send path params in the URL', async () => {
    const fetch = stubFetch(Response.json({ apiToken: 'new' }));

    await api.PUT('/api/users/{userId}/token', { params: { path: { userId: 7 } } });

    const request = fetch.mock.calls[0][0];
    expect(request.method).toBe('PUT');
    expect(new URL(request.url).pathname).toBe('/api/users/7/token');
  });

  it('should build the manifest URL with an encoded token', () => {
    expect(manifestUrl('a/b')).toBe(
      `${window.location.origin}/api/auth/a%2Fb/manifest.json`,
    );
  });
});
