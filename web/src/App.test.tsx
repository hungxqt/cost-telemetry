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
  provider: '',
  by_provider: [
    { key: 'aws', amount: '1000' },
    { key: 'azure', amount: '234.565' },
  ],
  by_service_category: [
    { key: 'Compute', amount: '1000' },
    { key: '', amount: '234.565' },
  ],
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
      assurance: 'provider_api',
      reconciled: true,
      checked_at: '2026-11-03T00:00:00Z',
    },
    {
      source_id: 'gcp-billing',
      billing_period: '2026-10',
      currency: 'USD',
      reference: 'gcp_standard_export',
      reference_amount: '200',
      mart_amount: '200',
      difference_ratio: '0',
      within_tolerance: true,
      assurance: 'same_origin',
      reconciled: false,
      checked_at: '2026-11-03T00:00:00Z',
    },
  ],
}

function route(handlers: Record<string, (init?: RequestInit) => Response>) {
  const fetchMock = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>((input, init) => {
    const url = String(input)
    const key = Object.keys(handlers).find((k) => url.startsWith(k))
    return Promise.resolve(key ? (handlers[key] as (init?: RequestInit) => Response)(init) : new Response('not found', { status: 404 }))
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
    expect(screen.getByText('Within tolerance')).toBeDefined()
    // A same-origin check is shown as a cross-check, never as reconciled.
    expect(screen.getByText('Same-origin cross-check')).toBeDefined()
    expect(screen.getByText('Same origin')).toBeDefined()
    expect(screen.getAllByText('Azure').length).toBe(2)
    expect(screen.getByText('Unclassified')).toBeDefined()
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
    fireEvent.click(screen.getByRole('tab', { name: 'Nhật ký audit' }))
    fireEvent.click(screen.getByRole('button', { name: 'Kiểm chuỗi hash' }))
    expect(await screen.findByText('Chuỗi hợp lệ (12)')).toBeDefined()
  })

  it('imports a budget file and lists the rows that do not match the template', async () => {
    window.location.hash = '#/budgets'
    const analyst = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'budgets:read', 'budgets:import'] }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.4.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(analyst),
      '/api/v1/budgets/status': () =>
        json({
          month: '2027-03',
          version: { version_id: 'v1', version_no: 1, name: 'FY27', metric: 'billed_cost', currency: 'USD', status: 'approved', source_filename: 'a.xlsx', source_sha256: 'x', line_count: 1, total_amount: '1000', created_by: 'u9', created_at: '2027-03-01T00:00:00Z' },
          lines: [{ line_no: 1, dimension: '', value: '', month: '2027-03', amount: '1000', thresholds: [80, 100], actual: '1200', percent: '120' }],
        }),
      '/api/v1/budgets/versions': (init?: RequestInit) =>
        init?.method === 'POST'
          ? json({ type: 'about:blank', title: 'Unprocessable Entity', status: 422, code: 'invalid_file', errors: [{ row: 3, column: 'amount', message: 'is not a number' }] }, 422)
          : json({ versions: [{ version_id: 'v2', version_no: 2, name: 'draft', metric: 'billed_cost', currency: 'USD', status: 'draft', source_filename: 'b.xlsx', source_sha256: 'x', line_count: 2, total_amount: '5', created_by: 'u1', created_at: '2027-03-02T00:00:00Z' }] }),
    })
    render(<App />)
    expect(await screen.findByText('120.0%')).toBeDefined()
    expect(screen.getByRole('button', { name: 'Gửi duyệt' })).toBeDefined()
    fireEvent.change(screen.getByLabelText('Tên phiên bản'), { target: { value: 'FY28' } })
    fireEvent.change(screen.getByLabelText('File .xlsx'), { target: { files: [new File(['x'], 'plan.xlsx')] } })
    const form = screen.getByRole('button', { name: 'Import phiên bản mới' }).closest('form')
    fireEvent.submit(form as HTMLFormElement)
    expect(await screen.findByText('is not a number')).toBeDefined()
    const call = fetchMock.mock.calls.find((c) => c[1]?.method === 'POST')
    expect(call?.[1]?.body).toBeInstanceOf(FormData)
    expect((call?.[1]?.headers as Record<string, string>)['Content-Type']).toBeUndefined()
  })

  it('lists anomalies and acknowledges one', async () => {
    window.location.hash = '#/anomalies'
    const analyst = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'anomalies:read', 'anomalies:manage'] }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.4.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(analyst),
      '/api/v1/anomalies/rules': () => json({ rules: [], defaults: true, dimensions: [] }),
      '/api/v1/anomalies/a1/status': () => json({}),
      '/api/v1/anomalies': () =>
        json({
          anomalies: [{ anomaly_id: 'a1', source: 'rule', source_key: 'service', dimension: 'service', value: 'Amazon EC2', usage_date: '2027-03-15', currency: 'USD', metric: 'billed_cost', expected: '100', actual: '1500', impact: '1400', impact_percent: '1400', severity: 'critical', contributors: [{ dimension: 'usage_type', value: 'BoxUsage', impact: '1360' }], status: 'open', first_detected_at: '2027-03-16T00:00:00Z', last_detected_at: '2027-03-16T00:00:00Z' }],
        }),
    })
    render(<App />)
    expect(await screen.findByText(/service = Amazon EC2/)).toBeDefined()
    expect(screen.getByText('BoxUsage +1360.00')).toBeDefined()
    fireEvent.click(screen.getByRole('button', { name: 'Ghi nhận' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/a1/status'))
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ status: 'acknowledged', note: '' })
    })
  })

  it('shows deduplicated savings with evidence and lets the owner accept', async () => {
    window.location.hash = '#/optimization'
    const owner = { subject: 'u7', user_id: 'u7', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'findings:read', 'findings:respond'] }
    const finding = {
      finding_id: 'f1', recommendation_id: 'r-stop', category: 'resource', account_id: '222233334444', region: 'ap-southeast-1',
      resource_id: 'i-0abc', resource_type: 'Ec2Instance', action_type: 'Stop', current_summary: 'm5.large', recommended_summary: 'stop',
      currency: 'USD', monthly_cost: '70', monthly_savings: '55.50', implementation_effort: 'Low', restart_needed: false, rollback_possible: true,
      origin: 'ComputeOptimizer', counted: true, owner: 'billing', owner_user_id: 'u7', owner_email: 'owner@example.com',
      classification: 'idle', verification: 'confirmed', status: 'awaiting_owner', tags: {}, first_seen_at: '2027-03-01T00:00:00Z',
      evidence: { metrics: [{ metric: 'CPUUtilization', stat: 'Maximum', points: 14, avg: '2.5', max: '3.1' }] },
    }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.5.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(owner),
      '/api/v1/optimization/summary': () =>
        json({ lines: [
          { category: 'resource', status: 'awaiting_owner', currency: 'USD', findings: 1, monthly_savings: '55.5' },
          { category: 'resource', status: 'open', currency: 'USD', findings: 1, monthly_savings: '8' },
          { category: 'resource', status: 'rejected', currency: 'USD', findings: 1, monthly_savings: '1000' },
          { category: 'commitment', status: 'open', currency: 'USD', findings: 1, monthly_savings: '100' },
        ] }),
      '/api/v1/cost/coverage': () =>
        json({ month: '2027-03', scopes: [{ provider: 'aws', scope: 'compute', currency: 'USD', eligible_list_cost: '200', covered_list_cost: '150', coverage: '0.75', on_demand_cost: '40' }] }),
      '/api/v1/optimization/findings/f1/response': () => new Response(null, { status: 204 }),
      '/api/v1/optimization/findings': () => json({ findings: [finding] }),
      '/api/v1/optimization/actions': () => json({ actions: [] }),
    })
    render(<App />)
    // 55.5 + 8; rejected findings and commitments are not added.
    await waitFor(() => expect(screen.getByTestId('savings-total').textContent).toContain('63,50'))
    expect(await screen.findByText(/CPUUtilization Maximum: avg 2.5, max 3.1 \(14d\)/)).toBeDefined()
    // Compute coverage 150 / 200; database has no eligible usage.
    expect((await screen.findByTestId('coverage-compute')).textContent).toContain('75.0%')
    expect(screen.getByTestId('coverage-database').textContent).toContain('Không có usage đủ điều kiện')
    fireEvent.click(screen.getByRole('button', { name: 'Đồng ý' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/f1/response'))
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ decision: 'accept', note: '' })
    })
    expect(screen.queryByRole('button', { name: 'Đề xuất hành động' })).toBeNull()
  })

  it('asks the assistant and shows the answer with its sources', async () => {
    window.location.hash = '#/assistant'
    const user = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'assistant:use'] }
    let asked = false
    const answer = { message_id: 'm2', role: 'assistant', content: 'Chi phí tháng 3 là 1.234,57 USD.', status: 'done',
      citations: [{ tool: 'cost_query', input: {} }], created_at: '2027-03-20T00:00:01Z' }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.6.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(user),
      '/api/v1/assistant/status': () => json({ enabled: true, model_id: 'provider.model-v1', region: 'ap-southeast-1', routing: 'in-region', guardrail: true }),
      '/api/v1/assistant/questions': () => {
        asked = true
        return json({ conversation_id: 'c1', question: { ...answer, message_id: 'm1', role: 'user', content: 'q' }, answer: { ...answer, status: 'pending', content: '' } }, 202)
      },
      '/api/v1/assistant/conversations/c1': () =>
        json({ conversation_id: 'c1', title: 'q', updated_at: '2027-03-20T00:00:00Z',
          messages: [{ ...answer, message_id: 'm1', role: 'user', content: 'Chi phí tháng 3?', citations: [] }, answer] }),
      '/api/v1/assistant/conversations': () => json({ conversations: asked ? [{ conversation_id: 'c1', title: 'Chi phí tháng 3?', updated_at: '2027-03-20T00:00:00Z' }] : [] }),
    })
    render(<App />)
    expect(await screen.findByText(/provider.model-v1 · ap-southeast-1 · in-region/)).toBeDefined()
    fireEvent.change(screen.getByLabelText('Hỏi về chi phí, ngân sách, bất thường hoặc tiết kiệm'), { target: { value: 'Chi phí tháng 3?' } })
    fireEvent.click(screen.getByRole('button', { name: 'Gửi' }))
    expect(await screen.findByText('Chi phí tháng 3 là 1.234,57 USD.')).toBeDefined()
    expect(screen.getByText('Dựa trên: cost_query')).toBeDefined()
    const call = fetchMock.mock.calls.find((c) => String(c[0]) === '/api/v1/assistant/questions')
    expect(JSON.parse(String(call?.[1]?.body))).toEqual({ question: 'Chi phí tháng 3?' })
  })

  it('hides the assistant when AI is disabled', async () => {
    window.location.hash = '#/assistant'
    route({
      '/api/v1/version': () => json({ version: '0.6.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json({ ...me, permissions: [...me.permissions, 'assistant:use'] }),
      '/api/v1/assistant/status': () => json({ enabled: false, guardrail: false }),
      '/api/v1/assistant/conversations': () => json({ conversations: [] }),
    })
    render(<App />)
    expect(await screen.findByText(/Trợ lý AI đang tắt/)).toBeDefined()
  })

  it('signs in with break-glass credentials', async () => {
    window.location.hash = '#/breakglass'
    let signedIn = false
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.4.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => (signedIn ? json(me) : json({ type: 'about:blank', title: 'Unauthorized', status: 401, code: 'unauthenticated' }, 401)),
      '/api/v1/auth/breakglass': () => {
        signedIn = true
        return new Response(null, { status: 204 })
      },
      '/api/v1/cost/overview': () => json({ type: 'about:blank', title: 'Not Found', status: 404, code: 'no_data' }, 404),
      '/api/v1/ingest/runs': () => json({ runs: [] }),
    })
    render(<App />)
    fireEvent.change(await screen.findByLabelText('E-mail'), { target: { value: 'ops@example.com' } })
    fireEvent.change(screen.getByLabelText('Mật khẩu'), { target: { value: 'secret' } })
    fireEvent.change(screen.getByLabelText('Mã TOTP 6 số'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Đăng nhập' }))
    await waitFor(() => expect(window.location.hash).toBe('#/'))
    const call = fetchMock.mock.calls.find((c) => String(c[0]) === '/api/v1/auth/breakglass')
    expect(JSON.parse(String(call?.[1]?.body))).toEqual({ email: 'ops@example.com', password: 'secret', code: '123456' })
    expect((call?.[1]?.headers as Record<string, string>)['X-CT-Request']).toBe('1')
  })
  it('shows a period with its versions and requests a restatement', async () => {
    window.location.hash = '#/chargeback'
    const user = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'chargeback:read', 'chargeback:manage'] }
    const total = { currency: 'USD', usage: '850.004', adjustments: '0', total: '850.004', billed_cost: '1000', unallocated: '250' }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.7.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(user),
      '/api/v1/chargeback/cost-centers': () => json({ cost_centers: [{ cost_center_id: 'ENG', name: 'Engineering', gl_account: '6100', active: true }] }),
      '/api/v1/chargeback/mapping': () => json({ dimension: 'sub_account_id', values: [{ value: '111111111111', cost_center_id: 'ENG' }] }),
      '/api/v1/chargeback/periods/': (init) =>
        init?.method === 'POST'
          ? json({ version: {}, approval: {} }, 201)
          : json({
              billing_period: '2027-03', status: 'locked', current_version: 1, ended: true, dimension: 'sub_account_id',
              versions: [{ version: 1, kind: 'close', status: 'approved', reason: '', dimension: 'sub_account_id', basis: 'effective_cost',
                content_hash: 'a'.repeat(64), line_count: 3, totals: [total], reconciliation: [], source_runs: {}, requested_by: 'u2', requested_at: '2027-04-10T00:00:00Z' }],
              reconciliation: [{ source_id: 'payer', currency: 'USD', mart_billed_cost: '1000.004', ok: true }],
              preview: [{ cost_center_id: '', name: '', currency: 'USD', usage: '260', adjustments: '0', total: '260' },
                { cost_center_id: 'ENG', name: 'Engineering', currency: 'USD', usage: '600.004', adjustments: '0', total: '600.004' }],
              preview_totals: [total], drift: [{ currency: 'USD', locked: '850.004', current: '860.004', difference: '10' }], adjustments: [], invoices: [],
            }),
    })
    render(<App />)
    expect(await screen.findByText('Chưa phân bổ')).toBeDefined()
    expect(screen.getByRole('link', { name: 'Journal' }).getAttribute('href')).toBe('/api/v1/chargeback/periods/2027-03/versions/1/journal')
    expect(screen.getByRole('status').textContent).toContain('restatement')
    fireEvent.change(screen.getByLabelText('Lý do', { selector: 'input:not([required])' }), { target: { value: 'late RDS usage' } })
    fireEvent.click(screen.getByRole('button', { name: 'Gửi duyệt restatement' }))
    await waitFor(() => expect(fetchMock.mock.calls.some((c) => String(c[0]).endsWith('/versions') && c[1]?.method === 'POST')).toBe(true))
    const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/versions'))
    expect(JSON.parse(String(call?.[1]?.body))).toEqual({ kind: 'restatement', reason: 'late RDS usage', override_reason: '' })
  })

  it('works a ticket through its checklist', async () => {
    window.location.hash = '#/tickets'
    const user = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'tickets:read', 'tickets:respond'] }
    const ticket = { ticket_id: 't1', ticket_no: 7, title: 'Stop i-0abc', description: '', kind: 'action', priority: 'p2', status: 'resolved',
      assignee_id: 'u1', assignee_email: 'ops@example.com', created_by: 'u2', created_at: '2027-03-15T00:00:00Z', updated_at: '2027-03-15T00:00:00Z',
      response_due_at: '2027-03-15T04:00:00Z', resolve_due_at: '2027-03-16T00:00:00Z', response_breached: false, resolve_breached: true,
      checklist: [{ item_no: 1, text: 'Rollback plan confirmed' }], events: [], followups: [{ day: 7, due_at: '2027-03-22T00:00:00Z', status: 'pending', observed: {} }] }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.7.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(user),
      '/api/v1/tickets/t1/checklist/1': () => json({ ...ticket, checklist: [{ item_no: 1, text: 'Rollback plan confirmed', done_by: 'u1', done_at: '2027-03-16T00:00:00Z' }] }),
      '/api/v1/tickets/t1': () => json(ticket),
      '/api/v1/tickets': () => json({ tickets: [ticket] }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'Stop i-0abc' }))
    expect(await screen.findByText('D+7: Đang chờ')).toBeDefined()
    expect(screen.getByText(/quá hạn SLA/)).toBeDefined()
    // Owners (tickets:respond) cannot close: only "In progress" is offered.
    expect(screen.queryByRole('button', { name: 'Đã đóng' })).toBeNull()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Rollback plan confirmed' }))
    await waitFor(() => expect(fetchMock.mock.calls.some((c) => String(c[0]) === '/api/v1/tickets/t1/checklist/1' && c[1]?.method === 'PUT')).toBe(true))
  })

  it('shows each provider, its state and what it supports', async () => {
    window.location.hash = '#/sources'
    const user = { subject: 'u1', user_id: 'u1', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'sources:read'] }
    const capability = (supported: boolean, detail: string) => ({ supported, detail })
    const descriptor = (name: string, display: string, kind: string, coverage: boolean) => ({
      name,
      display_name: display,
      kinds: [kind],
      schemas: ['v1'],
      capabilities: { cost_export: capability(true, 'export'), commitment_coverage: capability(coverage, coverage ? 'yes' : 'no commitment columns') },
    })
    const status = (provider: string, st: string, reconciliation: string, sources: number) => ({
      provider,
      display_name: provider,
      status: st,
      sources,
      healthy: sources,
      reconciliation,
      statuses: {},
      messages: [],
      capabilities: {},
      sources_detail: [],
      ...(sources > 0 ? { data_through: '2027-03-30' } : {}),
    })
    const sources = [
      {
        id: 'gcp-billing',
        name: 'Billing account',
        provider: 'gcp',
        kind: 'gcp_focus',
        enabled: true,
        location: 'bq://prj.ds.focus',
        scope_type: 'billing_account',
        identity: { method: 'workload_identity', issuer: 'https://sts.amazonaws.com', subject: 'arn:aws:iam::111122223333:role/tenant', audience: 'ct-src-0123' },
        health: { status: 'ok', data_through: '2027-03-30' },
        reconciliation: [{ reference: 'gcp_standard_export', assurance: 'same_origin', status: 'passed', reconciled: false }],
        created_at: '2027-03-01T00:00:00Z',
      },
    ]
    route({
      '/api/v1/version': () => json({ version: '0.9.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(user),
      '/api/v1/providers': () =>
        json({
          providers: [descriptor('aws', 'AWS', 'aws_cur2', true), descriptor('gcp', 'Google Cloud', 'gcp_focus', false)],
          status: [status('aws', 'ok', 'reconciled', 1), status('gcp', 'ok', 'cross_checked', 1)],
        }),
      '/api/v1/sources': () => json({ sources }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    const gcp = await screen.findByTestId('provider-gcp')
    // Google Cloud has no independent reference: a same-origin check is never "reconciled".
    expect(gcp.textContent).toContain('Same-origin cross-check')
    expect(screen.getByTestId('provider-aws').textContent).toContain('Reconciled')
    expect(screen.getAllByText('Not supported').length).toBe(1)
    fireEvent.click(screen.getByRole('tab', { name: 'Sources' }))
    expect(await screen.findByText('Billing account')).toBeDefined()
    expect(screen.getByText('gcp-billing')).toBeDefined()
  })

  it('lets an administrator allow Azure data in the data policy', async () => {
    window.location.hash = '#/sources'
    const admin = { subject: 'u9', user_id: 'u9', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'sources:read', 'governance:manage'] }
    const policy = {
      allowed_providers: ['aws'],
      source_locations: [],
      processing_regions: [],
      raw_retention_days: 400,
      aggregate_retention_months: 37,
      ai_processing: true,
      version: 0,
    }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.9.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(admin),
      '/api/v1/providers': () => json({ providers: [], status: [] }),
      '/api/v1/governance/policy': (init) =>
        init?.method === 'PUT' ? json({ ...policy, allowed_providers: ['aws', 'azure'], version: 1 }) : json({ policy, processing_region: 'ap-southeast-1' }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    fireEvent.click(await screen.findByRole('tab', { name: 'Data policy' }))
    expect(await screen.findByText('The tenant uses the default policy.')).toBeDefined()
    fireEvent.click(screen.getByRole('checkbox', { name: 'Azure' }))
    fireEvent.change(screen.getByLabelText('Reason for the change (audited)'), { target: { value: 'finance approved Azure data' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save' }))
    await waitFor(() => expect(fetchMock.mock.calls.some((c) => String(c[0]) === '/api/v1/governance/policy' && c[1]?.method === 'PUT')).toBe(true))
    const call = fetchMock.mock.calls.find((c) => c[1]?.method === 'PUT')
    expect(JSON.parse(String(call?.[1]?.body))).toEqual({
      allowed_providers: ['aws', 'azure'],
      source_locations: [],
      processing_regions: [],
      raw_retention_days: 400,
      aggregate_retention_months: 37,
      ai_processing: true,
      expected_version: 0,
      reason: 'finance approved Azure data',
    })
  })

  it('converts a month with several currencies only with a named rate set', async () => {
    const set = { rate_set_id: '00000000-0000-4000-8000-000000000001', name: 'treasury', effective_date: '2026-11-30', version: 2, source: 'treasury', created_at: '2026-12-01T00:00:00Z' }
    const fetchMock = route({
      '/api/v1/version': () => json({ version: '0.9.0', commit: 'abc', go_version: 'go1.27.5' }),
      '/api/v1/me': () => json(me),
      '/api/v1/cost/overview': () => json({ ...overview, currencies: ['USD', 'EUR', 'JPY'] }),
      '/api/v1/fx/rate-sets': () => json({ rate_sets: [set] }),
      '/api/v1/cost/converted': () =>
        json({
          month: '2026-11',
          metric: 'billed_cost',
          provider: '',
          to_currency: 'USD',
          rate_set: set,
          lines: [
            { currency: 'EUR', amount: '200.10', rate: '1.0825', converted: '216.60825' },
            { currency: 'JPY', amount: '15000' },
            { currency: 'USD', amount: '1000', rate: '1', converted: '1000' },
          ],
          missing: ['JPY'],
          total: '1216.60825',
          complete: false,
        }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    const conv = await screen.findByTestId('conversion')
    expect(conv.textContent).toContain('$1,216.61')
    expect(conv.textContent).toContain('Incomplete')
    expect(conv.textContent).toContain('No rate for: JPY')
    const call = fetchMock.mock.calls.find((c) => String(c[0]).startsWith('/api/v1/cost/converted'))
    expect(String(call?.[0])).toContain('rate_set=00000000-0000-4000-8000-000000000001')
  })
})
