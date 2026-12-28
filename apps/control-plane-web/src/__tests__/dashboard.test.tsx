import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { Dashboard } from '@/components/dashboard';

afterEach(() => {
  cleanup();
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it('runs a lifecycle action from the selected desktop card', async () => {
  let stopped = false;
  const fetchMock = vi.fn().mockImplementation((input: string, options?: RequestInit) => {
    if (input === '/api/fleet/desktops' && options?.method !== 'POST') {
      return Promise.resolve(
        Response.json([
          {
            desktop_id: 'd-first',
            desktop_name: 'First',
            lifecycle_state: stopped ? 'stopped' : 'ready',
            github_owner: 'orchael',
            region: 'us-east-2',
            updated_at: '2026-10-27T00:00:00Z'
          }
        ])
      );
    }
    if (input.endsWith('/stop')) {
      stopped = true;
      return Promise.resolve(
        Response.json(
          { id: 'job-1', action: 'stop', desktop_id: 'd-first', state: 'queued' },
          { status: 202 }
        )
      );
    }
    return Promise.resolve(
      Response.json({ id: 'job-1', action: 'stop', desktop_id: 'd-first', state: 'succeeded' })
    );
  });
  vi.stubGlobal('fetch', fetchMock);
  render(<Dashboard />);
  const card = (await screen.findByText('First')).closest('aside')!;
  fireEvent.click(within(card).getByRole('button', { name: 'Stop' }));
  await waitFor(() => expect(within(card).getByText('stopped')).toBeInTheDocument());
  expect(fetchMock).toHaveBeenCalledWith(
    '/api/fleet/desktops/d-first/stop',
    expect.objectContaining({ method: 'POST' })
  );
  expect(localStorage.getItem('desktopctl-companion-job')).toBeNull();
});

it('retries a lost create response with the same request key', async () => {
  const key = '22222222-2222-4222-a222-222222222222';
  vi.stubGlobal('crypto', {
    getRandomValues: (bytes: Uint8Array) => {
      bytes.fill(0x22);
      return bytes;
    }
  });
  vi.spyOn(window, 'confirm').mockReturnValue(true);
  let creates = 0;
  const fetchMock = vi.fn().mockImplementation((input: string, options?: RequestInit) => {
    if (input === '/api/fleet/desktops' && options?.method === 'POST') {
      creates++;
      return creates === 1
        ? Promise.reject(new Error('connection lost'))
        : Promise.resolve(
            Response.json(
              { id: 'job-1', action: 'create', desktop_id: 'd-first', state: 'queued' },
              { status: 202 }
            )
          );
    }
    if (input === '/api/fleet/desktops') return Promise.resolve(Response.json([]));
    return Promise.resolve(
      Response.json({ id: 'job-1', action: 'create', desktop_id: 'd-first', state: 'succeeded' })
    );
  });
  vi.stubGlobal('fetch', fetchMock);
  render(<Dashboard />);
  fireEvent.click(screen.getByRole('button', { name: 'Create desktop' }));
  fireEvent.change(screen.getByRole('textbox', { name: 'GitHub owner' }), {
    target: { value: 'orchael' }
  });
  fireEvent.change(
    screen.getByRole('textbox', { name: /Bridgectl package version for an older AMI/i }),
    { target: { value: '1.8.0' } }
  );
  fireEvent.click(screen.getByRole('button', { name: /^Create$/ }));
  const retry = await screen.findByRole('button', { name: 'Retry create request' });
  expect(localStorage.getItem('desktopctl-companion-create-request')).toContain(key);
  fireEvent.click(retry);
  await waitFor(() =>
    expect(localStorage.getItem('desktopctl-companion-create-request')).toBeNull()
  );
  const submissions = fetchMock.mock.calls.filter(
    ([path, options]) => path === '/api/fleet/desktops' && options?.method === 'POST'
  );
  expect(submissions).toHaveLength(2);
  expect(submissions[0][1].headers['X-Idempotency-Key']).toBe(key);
  expect(submissions[1][1].headers['X-Idempotency-Key']).toBe(key);
  expect(JSON.parse(submissions[0][1].body)).toMatchObject({ bridge_package_version: '1.8.0' });
  expect(submissions[1][1].body).toBe(submissions[0][1].body);
});

it('selects a fleet row in the summary card and links to the full details page', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation((input: string) =>
      Promise.resolve(
        Response.json(
          input.endsWith('/access')
            ? {
                url: input.includes('d-second')
                  ? 'https://second.example.com:8443/access?token=second-session'
                  : 'https://first.example.com:8443/access?token=first-session'
              }
            : [
                {
                  desktop_id: 'd-first',
                  desktop_name: 'First',
                  lifecycle_state: 'ready',
                  github_owner: 'orchael',
                  region: 'us-east-2',
                  updated_at: '2026-10-27T00:00:00Z',
                  novnc_url: 'https://first.example.com:8443/novnc/vnc.html'
                },
                {
                  desktop_id: 'd-second',
                  desktop_name: 'Second',
                  lifecycle_state: 'ready',
                  github_owner: 'orchael',
                  region: 'us-east-2',
                  updated_at: '2026-10-27T00:00:00Z',
                  novnc_url: 'https://second.example.com:8443/novnc/vnc.html'
                }
              ]
        )
      )
    )
  );
  render(<Dashboard />);
  const card = await screen.findByText('First');
  expect(card.closest('.detail')).toBeInTheDocument();
  fireEvent.click(screen.getByText('d-second ↗').closest('tr')!);
  expect(screen.getByText('Second').closest('.detail')).toBeInTheDocument();
  const selectedCard = screen.getByText('Second').closest('aside')!;
  expect(
    within(selectedCard).getByRole('link', { name: 'View all details for d-second' })
  ).toHaveAttribute('href', '/desktops/d-second');
  expect(await within(selectedCard).findByRole('link', { name: /open desktop/i })).toHaveAttribute(
    'href',
    'https://second.example.com:8443/access?token=second-session'
  );
  expect(within(selectedCard).queryByText(/token=second-session/)).not.toBeInTheDocument();
  expect(
    within(selectedCard).queryByRole('button', { name: 'Refresh desktop URL' })
  ).not.toBeInTheDocument();
});

it('retries a failed desktop access link when refreshing state', async () => {
  const liveURL = 'https://first.example.com:8443/access?token=recovered-session';
  let accessReads = 0;
  const desktop = {
    desktop_id: 'd-first',
    desktop_name: 'First',
    lifecycle_state: 'ready',
    github_owner: 'orchael',
    region: 'us-east-2',
    updated_at: '2026-10-27T00:00:00Z',
    novnc_url: 'https://first.example.com:8443/novnc/vnc.html'
  };
  const fetchMock = vi.fn().mockImplementation((input: string) => {
    if (input.endsWith('/access')) {
      accessReads++;
      return Promise.resolve(
        accessReads === 1
          ? Response.json({ error: 'temporary SSH failure' }, { status: 503 })
          : Response.json({ url: liveURL })
      );
    }
    if (input.endsWith('/refresh'))
      return Promise.resolve(
        Response.json(
          { id: 'job-1', action: 'refresh', desktop_id: 'd-first', state: 'queued' },
          { status: 202 }
        )
      );
    if (input.endsWith('/jobs/job-1'))
      return Promise.resolve(
        Response.json({ id: 'job-1', action: 'refresh', desktop_id: 'd-first', state: 'succeeded' })
      );
    return Promise.resolve(Response.json([desktop]));
  });
  vi.stubGlobal('fetch', fetchMock);
  render(<Dashboard />);
  const card = (await screen.findByText('First')).closest('aside')!;
  expect(await within(card).findByText('Could not get desktop access URL')).toBeInTheDocument();
  fireEvent.click(within(card).getByRole('button', { name: 'Refresh state' }));
  expect(await within(card).findByRole('link', { name: /open desktop/i })).toHaveAttribute(
    'href',
    liveURL
  );
  expect(accessReads).toBe(2);
});
