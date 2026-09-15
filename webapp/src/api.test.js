import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from './api.js';

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe('api', () => {
  it('sends JSON requests and returns the decoded body', async () => {
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({ nodes: 3 }),
    });
    vi.stubGlobal('fetch', fetchMock);

    await expect(api('/api/overview')).resolves.toEqual({ nodes: 3 });
    expect(fetchMock).toHaveBeenCalledWith('/api/overview', {
      headers: { 'Content-Type': 'application/json' },
    });
  });

  it('surfaces API errors from JSON and falls back to status text', async () => {
    vi.stubGlobal('fetch', vi.fn()
      .mockResolvedValueOnce({ ok: false, statusText: 'Bad Request', json: async () => ({ error: 'Invalid query' }) })
      .mockResolvedValueOnce({ ok: false, statusText: 'Unavailable', json: async () => { throw new Error('not JSON'); } }));

    await expect(api('/api/query')).rejects.toThrow('Invalid query');
    await expect(api('/api/query')).rejects.toThrow('Unavailable');
  });
});
