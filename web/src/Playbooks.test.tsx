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

// route answers a request with the first handler whose key the URL starts
// with, so the more specific paths come first.
function route(handlers: Record<string, (init?: RequestInit) => Response>) {
  const fetchMock = vi.fn<(input: RequestInfo | URL, init?: RequestInit) => Promise<Response>>((input, init) => {
    const url = String(input)
    const key = Object.keys(handlers).find((k) => url.startsWith(k))
    return Promise.resolve(key ? (handlers[key] as (init?: RequestInit) => Response)(init) : new Response('not found', { status: 404 }))
  })
  vi.stubGlobal('fetch', fetchMock)
  return fetchMock
}

const text = (en: string) => ({ vi: en, en })
const hash = 'c0550e189d1a9635bd584d6b76b1ea7ca8f1c6cbbb10e059fd9372bf9f6b3ddf'

const action = {
  action_id: 'a1', finding_id: 'f1', summary: 'move data volume to gp3', risk: 'low', reversible: true, status: 'approved', proposed_by: 'u2',
  proposed_at: '2027-01-10T00:00:00Z', account_id: '111122223333', region: 'ap-southeast-1', resource_id: 'vol-0abc', resource_type: 'EbsVolume',
  action_type: 'Upgrade', recommended_summary: 'gp3', monthly_savings: '40', currency: 'USD', plan_id: 'p1', approved_until: '2027-01-15T03:00:00Z',
}

const plan = {
  plan_id: 'p1', action_id: 'a1', seq: 1, playbook_id: 'aws.ebs.gp2-to-gp3', playbook_version: 1, playbook_hash: hash, origin: 'builtin',
  provider: 'aws', account_id: '111122223333', region: 'ap-southeast-1', resource_type: 'EbsVolume', resource_id: 'vol-0abc', risk: 'low',
  reversibility: 'automatic', managed: true, status: 'ready', plan_hash: hash, created_by: 'u2', created_at: '2027-01-12T03:00:00Z',
  inspected_at: '2027-01-12T03:00:05Z', parameters: { target_iops: '6000', target_throughput: '250' }, attestations: [],
  change: { before: { 'volume.type': 'gp2', 'volume.iops': '1500' }, after: { 'volume.type': 'gp3', 'volume.iops': '6000' } },
  checks: [
    { id: 'resource_exists', level: 'block', status: 'pass', message: text('The resource exists.') },
    { id: 'no_relation', level: 'warn', status: 'fail', message: text('The launch template still creates gp2.') },
  ],
  rendered: {
    title: text('Change an EBS volume from gp2 to gp3'), summary: text('Modifies the volume type in place.'), downtime: 'none', dry_run: 'none',
    rollback_immediate: false, parameters: [{ name: 'target_iops', title: text('gp3 IOPS'), value: '6000' }], attestations: [],
    steps: [{ text: text('Modify the volume to gp3.'), command: 'aws ec2 modify-volume --volume-id vol-0abc --volume-type gp3 --iops 6000' }],
    rollback_steps: [{ text: text('Change it back to gp2.') }], verify_steps: [], iac: [], notes: [text('The rollback is not immediate.')],
  },
  savings: {
    estimated_monthly: '40', currency: 'USD', no_savings: false,
    incurred: [{ component: 'gp3_iops_above_baseline', quantity: '3000', unit: 'IOPS-month', note: text('IOPS above 3,000 are billed separately.') }],
    notes: [text('Realized savings are lower than the estimate.')],
  },
  resource_state: 'in-use',
}

const view = {
  action_id: 'a1', action_status: 'approved', mode: 'managed', plan, history: [], playbooks: [],
  approval: { plan_hash: hash, until: '2027-01-15T03:00:00Z', valid: true }, apply: { allowed: true },
  rollback: { allowed: false, reason: 'action_state', detail: 'the action is approved' },
}

const status = { deployment_mode: 'managed', tenant_mode: 'managed', effective_mode: 'managed', kill_switch: { on: false }, policy_version: 3 }

type Handlers = Record<string, (init?: RequestInit) => Response>

// base answers the page's requests. An override of a default handler keeps
// that handler's place; a new path goes first, before the more general ones.
function base(permissions: string[], overrides: Handlers = {}) {
  window.location.hash = '#/optimization'
  const defaults: Handlers = {
    '/api/v1/version': () => json({ version: '0.10.0', commit: 'abc', go_version: 'go1.27.5' }),
    '/api/v1/me': () => json({ subject: 'u5', user_id: 'u5', tenant_id: 'demo', permissions: ['authenticated', 'cost:read', 'findings:read', ...permissions] }),
    '/api/v1/optimization/remediation': () => json(status),
    '/api/v1/optimization/summary': () => json({ lines: [] }),
    '/api/v1/cost/coverage': () => json({ month: '2027-01', scopes: [] }),
    '/api/v1/optimization/findings': () => json({ findings: [] }),
    '/api/v1/optimization/actions/a1/plan': () => json(view),
    '/api/v1/optimization/actions/a1/executions': () => json({ executions: [] }),
    '/api/v1/optimization/actions': () => json({ actions: [action] }),
    '/api/v1/admin/remediation/policy': () => json({ active: { version: 3, policy: { mode: 'managed', rules: [] }, status: 'active', reason: 'dev' } }),
    '/api/v1/optimization/playbook-mappings': () => json({ mappings: [] }),
    '/api/v1/optimization/playbooks': () => json({ playbooks: [], custom_checks: [] }),
  }
  const added = Object.fromEntries(Object.entries(overrides).filter(([path]) => !(path in defaults)))
  const merged: Handlers = { ...added, ...defaults }
  for (const [path, handler] of Object.entries(overrides)) {
    if (path in defaults) merged[path] = handler
  }
  return route(merged)
}

describe('Optimization Playbooks', () => {
  it('shows the plan and starts the automation with the change ticket', async () => {
    const fetchMock = base(['actions:execute', 'remediation:stop'], {
      '/api/v1/admin/remediation/kill-switch': () => json({ on: true, reason: 'incident 42' }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Playbook' }))
    const panel = await screen.findByTestId('plan-a1')
    await waitFor(() => expect(panel.textContent).toContain(hash))
    // The four recovery classes and the dry run are said as they are.
    expect(panel.textContent).toContain('Automatic rollback, rollback is not immediate')
    expect(panel.textContent).toContain('No provider dry run')
    expect(panel.textContent).toContain('aws ec2 modify-volume --volume-id vol-0abc --volume-type gp3 --iops 6000')
    expect(panel.textContent).toContain('The launch template still creates gp2.')
    // Estimated savings and added cost are shown apart; added cost has no price.
    expect(panel.textContent).toContain("Estimated savings (the provider's figure): $40.00")
    expect(panel.textContent).toContain('Added cost (not priced): gp3_iops_above_baseline 3000 IOPS-month')
    expect(panel.textContent).toContain('Changes infrastructure through your automation')

    // A rollback is offered only for an implemented action.
    expect((screen.getByRole('button', { name: 'Roll back with automation' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Change ticket'), { target: { value: 'CHG-1042' } })
    fireEvent.click(screen.getByRole('button', { name: 'Run automation' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/a1/executions') && c[1]?.method === 'POST')
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ kind: 'apply', change_ref: 'CHG-1042' })
      expect((call?.[1]?.headers as Record<string, string>)['X-CT-Request']).toBe('1')
    })

    // Anyone on call can stop automation; this user cannot change the policy.
    expect((await screen.findByTestId('remediation-mode')).textContent).toBe('Managed (your automation)')
    expect(screen.queryByRole('button', { name: 'Save policy' })).toBeNull()
    fireEvent.change(screen.getByLabelText('Kill switch Reason'), { target: { value: 'incident 42' } })
    fireEvent.click(screen.getByRole('button', { name: 'Turn the kill switch on' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/kill-switch'))
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ on: true, reason: 'incident 42' })
    })
  })

  it('says why an automation cannot run and lets a person resolve an unknown outcome', async () => {
    const expired = { ...view, approval: { plan_hash: hash, until: '2027-01-11T03:00:00Z', valid: false },
      apply: { allowed: false, reason: 'approval_expired', detail: 'the approval expired at 2027-01-11T03:00:00Z' } }
    const unknown = { execution_id: 'e1', action_id: 'a1', plan_id: 'p1', plan_hash: hash, kind: 'apply', mode: 'managed', attempt: 1, status: 'unknown',
      verification: 'none', requested_by: 'u5', requested_at: '2027-01-12T04:00:00Z', cancel_requested: false, reason_code: 'start_unclear',
      status_reason: 'the provider gave no clear answer' }
    const fetchMock = base(['actions:execute'], {
      '/api/v1/optimization/actions/a1/plan': () => json(expired),
      '/api/v1/optimization/actions/a1/executions': () => json({ executions: [unknown] }),
      '/api/v1/optimization/executions/e1/resolution': () => json({ ...unknown, status: 'succeeded' }),
    })
    vi.stubGlobal('prompt', () => 'the volume is gp3 in the console')
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Playbook' }))
    const panel = await screen.findByTestId('plan-a1')
    await waitFor(() => expect(panel.textContent).toContain('Cannot run: The approval has expired: create a new plan and have it approved.'))
    expect((screen.getByRole('button', { name: 'Run automation' }) as HTMLButtonElement).disabled).toBe(true)
    expect(panel.textContent).toContain('This plan is not approved, or its approval has expired.')
    expect((await screen.findByTestId('execution-e1')).textContent).toContain('Unknown')
    fireEvent.click(screen.getByRole('button', { name: 'Resolve: The change happened' }))
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/e1/resolution'))
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ status: 'succeeded', note: 'the volume is gp3 in the console' })
    })
  })

  it('shows nothing of playbooks when the deployment is read-only', async () => {
    base(['actions:execute', 'remediation:manage'], {
      '/api/v1/optimization/remediation': () => json({ ...status, deployment_mode: 'off', tenant_mode: 'read_only', effective_mode: 'off' }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    expect(await screen.findByText('Upgrade vol-0abc')).toBeDefined()
    expect(screen.queryByRole('button', { name: 'Playbook' })).toBeNull()
    expect(screen.queryByText('Remediation settings')).toBeNull()
  })

  it('offers plans but no automation to a tenant in assisted mode', async () => {
    const assisted = { ...view, mode: 'assisted', action_status: 'proposed', plan: null, approval: { valid: false }, apply: undefined, rollback: undefined,
      playbooks: [{ playbook_id: 'aws.ec2.stop-idle-nonprod', version: 1, origin: 'builtin', title: text('Stop an idle EC2 instance outside production'),
        summary: text('Stops an instance.'), risk: 'medium', reversibility: 'automatic', managed: true, default: true, parameters: [],
        attestations: [{ id: 'not_standby', text: text('This is not a standby machine.') }] }] }
    const fetchMock = base(['actions:propose'], {
      '/api/v1/optimization/remediation': () => json({ ...status, tenant_mode: 'assisted', effective_mode: 'assisted' }),
      '/api/v1/optimization/actions/a1/plans': () => json({ ...plan, status: 'inspecting', plan_hash: undefined }, 202),
      '/api/v1/optimization/actions/a1/plan': () => json(assisted),
      '/api/v1/optimization/actions': () => json({ actions: [{ ...action, status: 'proposed' }] }),
    })
    render(<App />)
    fireEvent.click(await screen.findByRole('button', { name: 'English' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Playbook' }))
    // A plan needs every confirmation the playbook asks for.
    const create = (await screen.findByRole('button', { name: 'Create plan' })) as HTMLButtonElement
    expect(create.disabled).toBe(true)
    fireEvent.click(screen.getByLabelText('This is not a standby machine.'))
    expect(create.disabled).toBe(false)
    fireEvent.click(create)
    await waitFor(() => {
      const call = fetchMock.mock.calls.find((c) => String(c[0]).endsWith('/a1/plans'))
      expect(JSON.parse(String(call?.[1]?.body))).toEqual({ playbook_id: 'aws.ec2.stop-idle-nonprod', parameters: {}, attestations: ['not_standby'] })
    })
    expect(screen.queryByRole('button', { name: 'Run automation' })).toBeNull()
  })
})
