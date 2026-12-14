import createClient from 'openapi-fetch';

import type { paths } from './schema.gen';

const statusFallback = (status: number) => `HTTP error. Status: ${status}`;

/**
 * Reads a failed response's body up front, so a body that cannot be read
 * becomes the status message (openapi-fetch would reject the call instead).
 */
async function bufferErrorBody(response: Response): Promise<Response> {
  // Only 4xx/5xx: a 304 cannot be rebuilt with a body.
  if (response.status < 400) {
    return response;
  }
  let body: string;
  try {
    body = await response.text();
  } catch {
    body = statusFallback(response.status);
  }
  const headers = new Headers(response.headers);
  headers.delete('Content-Length');
  return new Response(body, {
    status: response.status,
    statusText: response.statusText,
    headers,
  });
}

export const api = createClient<paths>({
  baseUrl: window.location.origin,
  // Looked up on every call, so tests can stub fetch after this module loads.
  fetch: async (request) => bufferErrorBody(await globalThis.fetch(request)),
});

/**
 * Returns the response data, or throws an Error whose message is the error
 * body as text, exactly as the UI has always shown it ('' for an empty body).
 * openapi-fetch parses JSON error bodies, so those are stringified back.
 */
export function unwrap<T>(result: { data?: T; error?: unknown; response: Response }): T {
  if (result.response.ok) {
    return result.data as T;
  }
  const { error } = result;
  if (error === undefined) {
    // openapi-fetch skips reading bodies it knows are empty (204, Content-Length 0).
    throw new Error('');
  }
  throw new Error(typeof error === 'string' ? error : JSON.stringify(error));
}

export function manifestUrl(token: string): string {
  return `${window.location.origin}/api/auth/${encodeURIComponent(token)}/manifest.json`;
}
