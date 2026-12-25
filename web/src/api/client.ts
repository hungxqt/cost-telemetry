import type { components } from './schema'

// Types come from the OpenAPI contract (npm run gen:api), so a contract change
// breaks the build instead of the UI.
export type Schemas = components['schemas']
export type VersionInfo = Schemas['VersionInfo']
export type Me = Schemas['Me']
export type Metric = Schemas['Metric']
export type Overview = Schemas['Overview']
export type CostQuery = Schemas['CostQuery']
export type CostQueryResult = Schemas['CostQueryResult']
export type CostCatalog = Schemas['CostCatalog']
export type DimensionValues = Schemas['DimensionValues']
export type RunList = Schemas['RunList']
export type RunRequestAccepted = Schemas['RunRequestAccepted']
export type Problem = Schemas['Problem']
export type UserList = Schemas['UserList']
export type User = Schemas['User']
export type Role = Schemas['Role']
export type ChangeResult = Schemas['ChangeResult']
export type Approval = Schemas['Approval']
export type ApprovalList = Schemas['ApprovalList']
export type AuditList = Schemas['AuditList']
export type AuditVerification = Schemas['AuditVerification']

// ApiError carries the RFC 9457 problem returned by the API.
export class ApiError extends Error {
  readonly status: number
  readonly code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
  }
}

async function request<T>(method: 'GET' | 'POST', path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const init: RequestInit = {
    method,
    // X-CT-Request is the API's CSRF guard for cookie sessions; browsers send it
    // cross-site only after a CORS preflight, which the API never allows.
    headers: {
      Accept: 'application/json',
      ...(method === 'GET' ? {} : { 'X-CT-Request': '1' }),
      ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
    },
    credentials: 'same-origin',
  }
  if (body !== undefined) {
    init.body = JSON.stringify(body)
  }
  if (signal) {
    init.signal = signal
  }
  const res = await fetch(path, init)
  if (!res.ok) {
    let code = 'http_error'
    let detail = `${method} ${path} failed with status ${res.status}`
    if ((res.headers.get('Content-Type') ?? '').includes('json')) {
      const problem = (await res.json()) as Partial<Problem>
      code = problem.code ?? code
      detail = problem.detail ?? detail
    }
    throw new ApiError(res.status, code, detail)
  }
  if (res.status === 204) {
    return undefined as T
  }
  return (await res.json()) as T
}

export function getVersion(signal?: AbortSignal): Promise<VersionInfo> {
  return request('GET', '/api/v1/version', undefined, signal)
}

export function getMe(signal?: AbortSignal): Promise<Me> {
  return request('GET', '/api/v1/me', undefined, signal)
}

export function getOverview(month: string, metric: Metric, signal?: AbortSignal): Promise<Overview> {
  const q = new URLSearchParams({ month, metric })
  return request('GET', `/api/v1/cost/overview?${q.toString()}`, undefined, signal)
}

export function getCatalog(signal?: AbortSignal): Promise<CostCatalog> {
  return request('GET', '/api/v1/cost/catalog', undefined, signal)
}

export function queryCost(query: CostQuery, signal?: AbortSignal): Promise<CostQueryResult> {
  return request('POST', '/api/v1/cost/query', query, signal)
}

export function listDimensionValues(dimension: string, start: string, end: string, signal?: AbortSignal): Promise<DimensionValues> {
  const q = new URLSearchParams({ start, end, limit: '200' })
  return request('GET', `/api/v1/cost/dimensions/${encodeURIComponent(dimension)}/values?${q.toString()}`, undefined, signal)
}

export function listRuns(signal?: AbortSignal): Promise<RunList> {
  return request('GET', '/api/v1/ingest/runs?limit=10', undefined, signal)
}

export function requestRun(): Promise<RunRequestAccepted> {
  return request('POST', '/api/v1/ingest/runs')
}

// loginURL starts single sign-on and comes back to the current page.
export function loginURL(returnTo: string): string {
  return `/api/v1/auth/login?${new URLSearchParams({ return_to: returnTo }).toString()}`
}

export function logout(): Promise<void> {
  return request('POST', '/api/v1/auth/logout')
}

export function listUsers(signal?: AbortSignal): Promise<UserList> {
  return request('GET', '/api/v1/admin/users', undefined, signal)
}

export function createUser(email: string, displayName: string, roles: Role[]): Promise<{ user: User; change: ChangeResult }> {
  return request('POST', '/api/v1/admin/users', { email, display_name: displayName, roles })
}

export function changeRoles(userID: string, grant: Role[], revoke: Role[]): Promise<ChangeResult> {
  return request('POST', `/api/v1/admin/users/${encodeURIComponent(userID)}/roles`, { grant, revoke })
}

export function setLocked(userID: string, locked: boolean): Promise<void> {
  return request('POST', `/api/v1/admin/users/${encodeURIComponent(userID)}/${locked ? 'lock' : 'unlock'}`)
}

export function listApprovals(signal?: AbortSignal): Promise<ApprovalList> {
  return request('GET', '/api/v1/approvals?status=pending', undefined, signal)
}

export function decideApproval(requestID: string, approve: boolean, reason: string): Promise<Approval> {
  return request('POST', `/api/v1/approvals/${encodeURIComponent(requestID)}/decision`, { approve, reason })
}

export function listAudit(signal?: AbortSignal): Promise<AuditList> {
  return request('GET', '/api/v1/admin/audit?limit=200', undefined, signal)
}

export function verifyAudit(): Promise<AuditVerification> {
  return request('GET', '/api/v1/admin/audit/verify')
}
