import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { App } from './App'

afterEach(() => {
  cleanup()
  window.location.hash = ''
})

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
}

const me = { subject: 'local-developer', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'ingest:read', 'ingest:run'] }

const overview = {
  month: '2026-11',
  metric: 'billed_cost',
  currency: 'USD',
  currencies: ['USD'],
  month_to_date: '1234.5650000001',
  previous_month_same_period: '1000',
  previous_month: '3000.10',
  daily: [
    { period: '2026-11-01', amount: '600.0000000000' },
    { period: '2026-11-02', amount: '634.5650000001' },
  ],
  top_services: [{ key: 'Amazon Elastic Compute Cloud', amount: '900' }],
  top_accounts: [{ key: '210000000100', label: 'workload-01', amount: '1234.565' }],
  by_charge_category: [{ key: 'Usage', amount: '1234.565' }],
  freshness: { last_run_status: 'succeeded', data_through_date: '2026-11-02' },
  reconciliation: [
    {
      source_id: 'payer',
      billing_period: '2026-10',
      currency: 'USD',
      reference: 'cost_explorer',
      reference_amount: '1000',
      mart_amount: '1004.9',
      difference_ratio: '0.0049',
      within_tolerance: true,
      checked_at: '2026-11-03T00:00:00Z',
    },
  ],
}

function route(handlers: Record<string, () => Response>) {
  const fetchMock = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>((input) => {
    const url = String(input)
    const key = Object.keys(handlers).find((k) => url.startsWith(k))
    return Promise.resolve(key ? (handlers[key] as () => Response)() : new Response('not found', { status: 404 }))
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

describe('App', () => {
  it('asks to sign in when the API answers 401', async () => {
    route({
      '/api/v1/version': () => json({ version: '0.2.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json({ type: 'about:blank', title: 'Unauthorized', status: 401, code: 'unauthenticated' }, 401),
    })
    render(<App />)
    expect(await screen.findByText(/Cần đăng nhập/)).toBeDefined()
    expect(screen.getByRole('link', { name: 'Đăng nhập' }).getAttribute('href')).toBe('/api/v1/auth/login?return_to=%2F')
    expect(await screen.findByText('0.2.0')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'English' }))
    expect(screen.getByText(/Sign in with your organization account/)).toBeDefined()
  })

  it('shows the overview with exact amounts and the reconciliation', async () => {
    route({
      '/api/v1/version': () => json({ version: '0.2.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(me),
      '/api/v1/cost/overview': () => json(overview),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    const mtd = await screen.findByTestId('mtd')
    // 1234.5650000001 rounds half away from zero to 1,234.57.
    expect(mtd.textContent).toBe('$1,234.57')
    expect(screen.getByText(/\+23\.4% vs\. same days last month/)).toBeDefined()
    expect(screen.getByText('workload-01')).toBeDefined()
    expect(screen.getByText('0.490%')).toBeDefined()
    expect(screen.getByText('Within 0.5%')).toBeDefined()
  })

  it('requests a data refresh', async () => {
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.2.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(me),
      '/api/v1/cost/overview': () => json({ type: 'about:blank', title: 'Not Found', status: 404, code: 'no_data' }, 404),
      '/api/v1/ingest/runs': () => json({ job_id: 'j1', created: true }, 202),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Lấy dữ liệu mới' }))
    expect(await screen.findByText('Đã xếp hàng lượt lấy dữ liệu.')).toBeDefined()
    expect(screen.getByText(/Chưa có dữ liệu chi phí/)).toBeDefined()
    expect(fetchMock).toHaveBeenCalledWith('/api/v1/ingest/runs', expect.objectContaining({ method: 'POST' }))
  })

  it('runs a Cost Explorer query grouped by service', async () => {
    window.location.hash = '#/explorer'
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.2.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(me),
      '/api/v1/cost/catalog': () => json({ metrics: [], dimensions: [{ name: 'service', description: '' }], tag_prefix: 'tag:' }),
      '/api/v1/cost/query': () =>
        json({
          metric: 'billed_cost',
          start: '2026-10-01',
          end: '2026-12-01',
          granularity: 'month',
          group_by: ['service'],
          totals: { USD: '30.0000000000' },
          series: [
            { key: ['Amazon EC2'], other: false, currency: 'USD', total: '20', points: [{ period: '2026-10-01', amount: '10' }, { period: '2026-11-01', amount: '10' }] },
            { key: ['Amazon S3'], other: false, currency: 'USD', total: '10', points: [{ period: '2026-11-01', amount: '10' }] },
          ],
        }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Xem' }))
    expect((await screen.findByTestId('query-total')).textContent).toContain('30,00')
    expect(screen.getByText('Amazon S3')).toBeDefined()
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]) === '/api/v1/cost/query')
      expect(call).toBeDefined()
      const body = JSON.parse(String(call?.[1]?.body)) as { group_by: string[]; granularity: string }
      expect(body.group_by).toEqual(['service'])
      expect(body.granularity).toBe('month')
    })
  })

  it('shows administration to tenant admins and sends the CSRF header', async () => {
    window.location.hash = '#/admin'
    const admin = { subject: 'u1', user_id: 'u1', email: 'alice@example.com', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'users:read', 'users:manage', 'approvals:read', 'approvals:decide', 'audit:read'] }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.3.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(admin),
      '/api/v1/admin/users': () =>
        json({ users: [{ user_id: 'u2', email: 'bob@example.com', display_name: 'Bob', status: 'active', roles: ['viewer'], linked: false }], roles: ['viewer'] }),
      '/api/v1/approvals': () => json({ approvals: [{ request_id: 'r1', kind: 'role_change', summary: 'grant tenant_admin for user u2', payload: {}, status: 'pending', requested_by: 'u3', requested_at: '2026-12-25T01:00:00Z', expires_at: '2027-01-01T00:00:00Z' }] }),
      '/api/v1/admin/audit/verify': () => json({ events: 12, last_seq: 12, valid: true }),
      '/api/v1/admin/audit': () => json({ events: [] }),
      '/api/v1/admin/users/u2/lock': () => new Response(null, { status: 204 }),
    })
    render(<App />)
    expect(await screen.findByText('bob@example.com')).toBeDefined()
    expect(screen.getByText(/grant tenant_admin for user u2/)).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Khoá' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/lock'))
      expect((call?.[1]?.headers as Record<string, string>)['X-CT-Request']).toBe('1')
    })
    fireEvent.click(screen.getByRole('button', { name: 'Kiểm chuỗi hash' }))
    expect(await screen.findByText('Chuỗi hợp lệ (12)')).toBeDefined()
  })
})