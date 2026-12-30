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
export type CommitmentCoverage = Schemas['CommitmentCoverage']
export type ScopeCoverage = Schemas['ScopeCoverage']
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
export type BudgetVersion = Schemas['BudgetVersion']
export type BudgetVersionList = Schemas['BudgetVersionList']
export type BudgetVersionDetail = Schemas['BudgetVersionDetail']
export type BudgetStatus = Schemas['BudgetStatus']
export type RowError = Schemas['RowError']
export type Anomaly = Schemas['Anomaly']
export type AnomalyList = Schemas['AnomalyList']
export type AnomalyRules = Schemas['AnomalyRules']
export type Channel = Schemas['Channel']
export type ChannelList = Schemas['ChannelList']
export type ChannelInput = Schemas['ChannelInput']
export type ChannelPatch = Schemas['ChannelPatch']
export type ChannelCreated = Schemas['ChannelCreated']
export type DeliveryList = Schemas['DeliveryList']
export type OptimizationSummary = Schemas['OptimizationSummary']
export type Finding = Schemas['Finding']
export type FindingList = Schemas['FindingList']
export type FindingDetail = Schemas['FindingDetail']
export type FindingResponse = Schemas['FindingResponse']
export type Action = Schemas['Action']
export type ActionList = Schemas['ActionList']
export type ActionOutcome = Schemas['ActionOutcome']
export type Owners = Schemas['Owners']
export type AssistantStatus = Schemas['AssistantStatus']
export type Asked = Schemas['Asked']
export type AssistantMessage = Schemas['AssistantMessage']
export type Conversation = Schemas['Conversation']
export type ConversationList = Schemas['ConversationList']
export type AssistantUsage = Schemas['AssistantUsage']
export type CostCenter = Schemas['CostCenter']
export type ChargebackMapping = Schemas['ChargebackMapping']
export type ChargebackPeriodSummary = Schemas['ChargebackPeriodSummary']
export type ChargebackPeriod = Schemas['ChargebackPeriod']
export type PeriodVersion = Schemas['PeriodVersion']
export type PeriodVersionDetail = Schemas['PeriodVersionDetail']
export type VersionRequested = Schemas['VersionRequested']
export type Adjustment = Schemas['Adjustment']
export type AdjustmentInput = Schemas['AdjustmentInput']
export type InvoiceInput = Schemas['InvoiceInput']
export type Report = Schemas['Report']
export type ReportRequest = Schemas['ReportRequest']
export type ReportSchedule = Schemas['ReportSchedule']
export type Ticket = Schemas['Ticket']
export type TicketInput = Schemas['TicketInput']
export type TicketUpdate = Schemas['TicketUpdate']
export type SlaTargets = Schemas['SlaTargets']
export type ProviderName = Schemas['ProviderName']
export type ProviderList = Schemas['ProviderList']
export type ProviderStatus = Schemas['ProviderStatus']
export type ProviderDescriptor = Schemas['ProviderDescriptor']
export type Source = Schemas['Source']
export type SourceList = Schemas['SourceList']
export type SourceInput = Schemas['SourceInput']
export type SnapshotList = Schemas['SnapshotList']
export type CoverageCells = Schemas['CoverageCells']
export type SourceConflicts = Schemas['SourceConflicts']
export type AuthorityRule = Schemas['AuthorityRule']
export type DataPolicy = Schemas['DataPolicy']
export type DataPolicyInput = Schemas['DataPolicyInput']
export type DataPolicyStatus = Schemas['DataPolicyStatus']
export type RateSet = Schemas['RateSet']
export type RateSetInput = Schemas['RateSetInput']
export type RateSetList = Schemas['RateSetList']
export type Conversion = Schemas['Conversion']
export type Lineage = Schemas['Lineage']
export type RemediationStatus = Schemas['RemediationStatus']
export type KillSwitch = Schemas['KillSwitch']
export type PlanView = Schemas['PlanView']
export type Plan = Schemas['Plan']
export type PlanCheck = Schemas['PlanCheck']
export type PlaybookOption = Schemas['PlaybookOption']
export type PlaybookStep = Schemas['PlaybookStep']
export type PlaybookInfo = Schemas['PlaybookInfo']
export type PlaybookList = Schemas['PlaybookList']
export type PlaybookMappings = Schemas['PlaybookMappings']
export type CreatePlan = Schemas['CreatePlan']
export type Execution = Schemas['Execution']
export type ExecutionList = Schemas['ExecutionList']
export type ExecutionPolicy = Schemas['ExecutionPolicy']
export type ExecutionPolicyView = Schemas['ExecutionPolicyView']
export type RemediationConnection = Schemas['RemediationConnection']
export type RemediationConnectionInput = Schemas['RemediationConnectionInput']
export type LocalizedText = Schemas['LocalizedText']

// ApiError carries the RFC 9457 problem returned by the API.
export class ApiError extends Error {
  readonly status: number
  readonly code: string

  // rowErrors lists the problems of an invalid budget file.
  readonly rowErrors: RowError[]

  // reason is the stable code of a refusal by the execution policy or a
  // gate (code policy_denied), for example kill_switch or approval_expired.
  readonly reason: string

  constructor(status: number, code: string, message: string, rowErrors: RowError[] = [], reason = '') {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.rowErrors = rowErrors
    this.reason = reason
  }
}

type Method = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'

async function request<T>(method: Method, path: string, body?: unknown, signal?: AbortSignal): Promise<T> {
  const form = body instanceof FormData
  const init: RequestInit = {
    method,
    // X-CT-Request is the API's CSRF guard for cookie sessions; browsers send it
    // cross-site only after a CORS preflight, which the API never allows.
    headers: {
      Accept: 'application/json',
      ...(method === 'GET' ? {} : { 'X-CT-Request': '1' }),
      ...(body === undefined || form ? {} : { 'Content-Type': 'application/json' }),
    },
    credentials: 'same-origin',
  }
  if (body !== undefined) {
    init.body = form ? body : JSON.stringify(body)
  }
  if (signal) {
    init.signal = signal
  }
  const res = await fetch(path, init)
  if (!res.ok) {
    let code = 'http_error'
    let detail = `${method} ${path} failed with status ${res.status}`
    let rowErrors: RowError[] = []
    let reason = ''
    if ((res.headers.get('Content-Type') ?? '').includes('json')) {
      const problem = (await res.json()) as Partial<Problem> & { errors?: RowError[]; reason?: string }
      code = problem.code ?? code
      detail = problem.detail ?? detail
      rowErrors = problem.errors ?? []
      reason = problem.reason ?? ''
    }
    throw new ApiError(res.status, code, detail, rowErrors, reason)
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

export function getOverview(month: string, metric: Metric, signal?: AbortSignal, provider = '', currency = ''): Promise<Overview> {
  const q = new URLSearchParams({ month, metric })
  if (provider) q.set('provider', provider)
  if (currency) q.set('currency', currency)
  return request('GET', `/api/v1/cost/overview?${q.toString()}`, undefined, signal)
}

export function getProviders(signal?: AbortSignal): Promise<ProviderList> {
  return request('GET', '/api/v1/providers', undefined, signal)
}

export function listSources(signal?: AbortSignal): Promise<SourceList> {
  return request('GET', '/api/v1/sources', undefined, signal)
}

export function createSource(input: SourceInput): Promise<Source> {
  return request('POST', '/api/v1/sources', input)
}

export function setSourceEnabled(id: string, enabled: boolean): Promise<Source> {
  return request('PATCH', `/api/v1/sources/${encodeURIComponent(id)}`, { enabled })
}

export function checkSource(id: string): Promise<{ job_id: string }> {
  return request('POST', `/api/v1/sources/${encodeURIComponent(id)}/check`)
}

export function reloadSource(id: string, reason: string, billingPeriod = ''): Promise<{ request_id: string }> {
  return request('POST', `/api/v1/sources/${encodeURIComponent(id)}/reload`, { reason, billing_period: billingPeriod })
}

export function listSnapshots(id: string, signal?: AbortSignal): Promise<SnapshotList> {
  return request('GET', `/api/v1/sources/${encodeURIComponent(id)}/snapshots?limit=12`, undefined, signal)
}

export function getSourceCoverage(id: string, signal?: AbortSignal): Promise<CoverageCells> {
  return request('GET', `/api/v1/sources/${encodeURIComponent(id)}/coverage`, undefined, signal)
}

export function getConflicts(signal?: AbortSignal): Promise<SourceConflicts> {
  return request('GET', '/api/v1/sources/conflicts', undefined, signal)
}

export function setAuthority(rule: AuthorityRule): Promise<void> {
  return request('PUT', '/api/v1/sources/authorities', rule)
}

export function getLineage(month: string, signal?: AbortSignal): Promise<Lineage> {
  return request('GET', `/api/v1/cost/lineage?${new URLSearchParams({ month }).toString()}`, undefined, signal)
}

export function getDataPolicy(signal?: AbortSignal): Promise<DataPolicyStatus> {
  return request('GET', '/api/v1/governance/policy', undefined, signal)
}

export function setDataPolicy(input: DataPolicyInput): Promise<DataPolicy> {
  return request('PUT', '/api/v1/governance/policy', input)
}

export function listRateSets(signal?: AbortSignal): Promise<RateSetList> {
  return request('GET', '/api/v1/fx/rate-sets', undefined, signal)
}

export function getRateSet(id: string, signal?: AbortSignal): Promise<RateSet> {
  return request('GET', `/api/v1/fx/rate-sets/${encodeURIComponent(id)}`, undefined, signal)
}

export function createRateSet(input: RateSetInput): Promise<RateSet> {
  return request('POST', '/api/v1/fx/rate-sets', input)
}

export function getConverted(month: string, metric: Metric, to: string, rateSet: string, provider = '', signal?: AbortSignal): Promise<Conversion> {
  const q = new URLSearchParams({ month, metric, to, rate_set: rateSet })
  if (provider) q.set('provider', provider)
  return request('GET', `/api/v1/cost/converted?${q.toString()}`, undefined, signal)
}

export function getCoverage(month: string, signal?: AbortSignal): Promise<CommitmentCoverage> {
  const q = new URLSearchParams({ month })
  return request('GET', `/api/v1/cost/coverage?${q.toString()}`, undefined, signal)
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

// ---- budgets ----

export const budgetTemplateURL = '/api/v1/budgets/template'

export function listBudgetVersions(signal?: AbortSignal): Promise<BudgetVersionList> {
  return request('GET', '/api/v1/budgets/versions', undefined, signal)
}

export function getBudgetVersion(id: string, signal?: AbortSignal): Promise<BudgetVersionDetail> {
  return request('GET', `/api/v1/budgets/versions/${encodeURIComponent(id)}`, undefined, signal)
}

export function importBudget(file: File, name: string, currency: string, metric: string): Promise<BudgetVersion> {
  const form = new FormData()
  form.set('file', file)
  form.set('name', name)
  form.set('currency', currency)
  form.set('metric', metric)
  return request('POST', '/api/v1/budgets/versions', form)
}

export function submitBudget(id: string): Promise<Approval> {
  return request('POST', `/api/v1/budgets/versions/${encodeURIComponent(id)}/submit`)
}

export function getBudgetStatus(month: string, signal?: AbortSignal): Promise<BudgetStatus> {
  return request('GET', `/api/v1/budgets/status?${new URLSearchParams({ month }).toString()}`, undefined, signal)
}

// ---- anomalies ----

export function listAnomalies(status: string, signal?: AbortSignal): Promise<AnomalyList> {
  return request('GET', `/api/v1/anomalies?${new URLSearchParams({ status }).toString()}`, undefined, signal)
}

export function setAnomalyStatus(id: string, status: Anomaly['status'], note: string): Promise<Anomaly> {
  return request('POST', `/api/v1/anomalies/${encodeURIComponent(id)}/status`, { status, note })
}

export function getAnomalyRules(signal?: AbortSignal): Promise<AnomalyRules> {
  return request('GET', '/api/v1/anomalies/rules', undefined, signal)
}

// ---- notification channels ----

export function listChannels(signal?: AbortSignal): Promise<ChannelList> {
  return request('GET', '/api/v1/admin/notification-channels', undefined, signal)
}

export function createChannel(input: ChannelInput): Promise<ChannelCreated> {
  return request('POST', '/api/v1/admin/notification-channels', input)
}

export function updateChannel(id: string, patch: ChannelPatch): Promise<Channel> {
  return request('PATCH', `/api/v1/admin/notification-channels/${encodeURIComponent(id)}`, patch)
}

export function deleteChannel(id: string): Promise<void> {
  return request('DELETE', `/api/v1/admin/notification-channels/${encodeURIComponent(id)}`)
}

export function testChannel(id: string): Promise<{ event_id: string }> {
  return request('POST', `/api/v1/admin/notification-channels/${encodeURIComponent(id)}/test`)
}

export function listDeliveries(signal?: AbortSignal): Promise<DeliveryList> {
  return request('GET', '/api/v1/admin/notification-deliveries?limit=50', undefined, signal)
}

// ---- break-glass ----

export function breakglassLogin(email: string, password: string, code: string): Promise<void> {
  return request('POST', '/api/v1/auth/breakglass', { email, password, code })
}
// ---- optimization ----

export const approvedActionsCSV = '/api/v1/optimization/actions/export'

export function getOptimizationSummary(signal?: AbortSignal): Promise<OptimizationSummary> {
  return request('GET', '/api/v1/optimization/summary', undefined, signal)
}

export function listFindings(params: { status?: string; mine?: boolean }, signal?: AbortSignal): Promise<FindingList> {
  const q = new URLSearchParams()
  if (params.status) q.set('status', params.status)
  if (params.mine) q.set('mine', 'true')
  return request('GET', `/api/v1/optimization/findings?${q.toString()}`, undefined, signal)
}

export function getFinding(id: string, signal?: AbortSignal): Promise<FindingDetail> {
  return request('GET', `/api/v1/optimization/findings/${encodeURIComponent(id)}`, undefined, signal)
}

export function requestOwner(id: string, note: string): Promise<void> {
  return request('POST', `/api/v1/optimization/findings/${encodeURIComponent(id)}/owner-request`, { note })
}

export function respondToFinding(id: string, response: FindingResponse): Promise<void> {
  return request('POST', `/api/v1/optimization/findings/${encodeURIComponent(id)}/response`, response)
}

export function proposeAction(findingID: string, summary: string): Promise<Action> {
  return request('POST', `/api/v1/optimization/findings/${encodeURIComponent(findingID)}/actions`, { summary })
}

export function listActions(signal?: AbortSignal): Promise<ActionList> {
  return request('GET', '/api/v1/optimization/actions', undefined, signal)
}

export function submitAction(id: string): Promise<Approval> {
  return request('POST', `/api/v1/optimization/actions/${encodeURIComponent(id)}/submit`)
}

export function recordOutcome(id: string, outcome: ActionOutcome): Promise<void> {
  return request('POST', `/api/v1/optimization/actions/${encodeURIComponent(id)}/outcome`, outcome)
}

export function getOwners(signal?: AbortSignal): Promise<Owners> {
  return request('GET', '/api/v1/optimization/owners', undefined, signal)
}

export function setOwners(owners: Owners): Promise<Owners> {
  return request('PUT', '/api/v1/optimization/owners', owners)
}
// ---- assistant ----

export function getAssistantStatus(signal?: AbortSignal): Promise<AssistantStatus> {
  return request('GET', '/api/v1/assistant/status', undefined, signal)
}

export function askAssistant(question: string, conversationID?: string): Promise<Asked> {
  return request('POST', '/api/v1/assistant/questions', conversationID ? { question, conversation_id: conversationID } : { question })
}

export function listConversations(signal?: AbortSignal): Promise<ConversationList> {
  return request('GET', '/api/v1/assistant/conversations', undefined, signal)
}

export function getConversation(id: string, signal?: AbortSignal): Promise<Conversation> {
  return request('GET', `/api/v1/assistant/conversations/${encodeURIComponent(id)}`, undefined, signal)
}

export function getAssistantUsage(signal?: AbortSignal): Promise<AssistantUsage> {
  return request('GET', '/api/v1/admin/assistant/usage', undefined, signal)
}
// ---- chargeback ----

const period = (p: string) => `/api/v1/chargeback/periods/${encodeURIComponent(p)}`

export function listCostCenters(signal?: AbortSignal): Promise<{ cost_centers: CostCenter[] }> {
  return request('GET', '/api/v1/chargeback/cost-centers', undefined, signal)
}

export function saveCostCenter(c: CostCenter): Promise<CostCenter> {
  return request('PUT', `/api/v1/chargeback/cost-centers/${encodeURIComponent(c.cost_center_id)}`, {
    name: c.name,
    gl_account: c.gl_account,
    active: c.active,
  })
}

export function getChargebackMapping(signal?: AbortSignal): Promise<ChargebackMapping> {
  return request('GET', '/api/v1/chargeback/mapping', undefined, signal)
}

export function setChargebackMapping(m: ChargebackMapping): Promise<void> {
  return request('PUT', '/api/v1/chargeback/mapping', m)
}

export function listChargebackPeriods(signal?: AbortSignal): Promise<{ periods: ChargebackPeriodSummary[] }> {
  return request('GET', '/api/v1/chargeback/periods', undefined, signal)
}

export function getChargebackPeriod(p: string, signal?: AbortSignal): Promise<ChargebackPeriod> {
  return request('GET', period(p), undefined, signal)
}

export function requestPeriodVersion(p: string, kind: 'close' | 'restatement', reason: string, overrideReason: string): Promise<VersionRequested> {
  return request('POST', `${period(p)}/versions`, { kind, reason, override_reason: overrideReason })
}

export function getPeriodVersion(p: string, version: number, signal?: AbortSignal): Promise<PeriodVersionDetail> {
  return request('GET', `${period(p)}/versions/${version}`, undefined, signal)
}

export function journalURL(p: string, version: number, delta = false): string {
  return `${period(p)}/versions/${version}/journal${delta ? '?delta=true' : ''}`
}

export function addAdjustment(p: string, a: AdjustmentInput): Promise<Adjustment> {
  return request('POST', `${period(p)}/adjustments`, a)
}

export function deleteAdjustment(id: string): Promise<void> {
  return request('DELETE', `/api/v1/chargeback/adjustments/${encodeURIComponent(id)}`)
}

export function saveInvoice(p: string, inv: InvoiceInput): Promise<void> {
  return request('PUT', `${period(p)}/invoices`, inv)
}

// ---- reports ----

export function listReports(signal?: AbortSignal): Promise<{ reports: Report[] }> {
  return request('GET', '/api/v1/reports', undefined, signal)
}

export function requestReport(r: ReportRequest): Promise<Report> {
  return request('POST', '/api/v1/reports', r)
}

export function getReport(id: string, signal?: AbortSignal): Promise<Report> {
  return request('GET', `/api/v1/reports/${encodeURIComponent(id)}`, undefined, signal)
}

export function reportFileURL(id: string, name: string): string {
  return `/api/v1/reports/${encodeURIComponent(id)}/files/${encodeURIComponent(name)}`
}

export function getReportSchedule(signal?: AbortSignal): Promise<ReportSchedule> {
  return request('GET', '/api/v1/admin/reports/schedule', undefined, signal)
}

export function setReportSchedule(s: ReportSchedule): Promise<ReportSchedule> {
  return request('PUT', '/api/v1/admin/reports/schedule', s)
}

// ---- tickets ----

export function listTickets(params: { status?: string; mine?: boolean }, signal?: AbortSignal): Promise<{ tickets: Ticket[] }> {
  const q = new URLSearchParams()
  if (params.status) q.set('status', params.status)
  if (params.mine) q.set('mine', 'true')
  return request('GET', `/api/v1/tickets?${q.toString()}`, undefined, signal)
}

export function createTicket(input: TicketInput): Promise<Ticket> {
  return request('POST', '/api/v1/tickets', input)
}

export function getTicket(id: string, signal?: AbortSignal): Promise<Ticket> {
  return request('GET', `/api/v1/tickets/${encodeURIComponent(id)}`, undefined, signal)
}

export function updateTicket(id: string, u: TicketUpdate): Promise<Ticket> {
  return request('PATCH', `/api/v1/tickets/${encodeURIComponent(id)}`, u)
}

export function setChecklistItem(id: string, no: number, done: boolean): Promise<Ticket> {
  return request('PUT', `/api/v1/tickets/${encodeURIComponent(id)}/checklist/${no}`, { done })
}

export function rollbackTicket(id: string, reason: string): Promise<Ticket> {
  return request('POST', `/api/v1/tickets/${encodeURIComponent(id)}/rollback`, { reason })
}

export function getTicketSla(signal?: AbortSignal): Promise<SlaTargets> {
  return request('GET', '/api/v1/tickets/sla', undefined, signal)
}

// ---- optimization playbooks (ADR-0017) ----

export function getRemediationStatus(signal?: AbortSignal): Promise<RemediationStatus> {
  return request('GET', '/api/v1/optimization/remediation', undefined, signal)
}

const actionPath = (id: string) => `/api/v1/optimization/actions/${encodeURIComponent(id)}`

export function getActionPlan(actionID: string, signal?: AbortSignal): Promise<PlanView> {
  return request('GET', `${actionPath(actionID)}/plan`, undefined, signal)
}

export function createActionPlan(actionID: string, input: CreatePlan): Promise<Plan> {
  return request('POST', `${actionPath(actionID)}/plans`, input)
}

export function planExportURL(actionID: string, lang: string): string {
  return `${actionPath(actionID)}/plan/export?${new URLSearchParams({ lang }).toString()}`
}

export function listExecutions(actionID: string, signal?: AbortSignal): Promise<ExecutionList> {
  return request('GET', `${actionPath(actionID)}/executions`, undefined, signal)
}

export function requestExecution(actionID: string, kind: 'apply' | 'rollback', changeRef: string): Promise<Execution> {
  return request('POST', `${actionPath(actionID)}/executions`, { kind, change_ref: changeRef })
}

export function cancelExecution(id: string, reason: string): Promise<Execution> {
  return request('POST', `/api/v1/optimization/executions/${encodeURIComponent(id)}/cancel`, { reason })
}

export function resolveExecution(id: string, status: 'succeeded' | 'failed', note: string): Promise<Execution> {
  return request('POST', `/api/v1/optimization/executions/${encodeURIComponent(id)}/resolution`, { status, note })
}

export function getExecutionPolicy(signal?: AbortSignal): Promise<ExecutionPolicyView> {
  return request('GET', '/api/v1/admin/remediation/policy', undefined, signal)
}

export function setExecutionPolicy(policy: ExecutionPolicy, reason: string): Promise<ExecutionPolicyView> {
  return request('PUT', '/api/v1/admin/remediation/policy', { policy, reason })
}

export function setKillSwitch(on: boolean, reason: string): Promise<KillSwitch> {
  return request('PUT', '/api/v1/admin/remediation/kill-switch', { on, reason })
}

export function listRemediationConnections(signal?: AbortSignal): Promise<{ connections: RemediationConnection[] }> {
  return request('GET', '/api/v1/admin/remediation/connections', undefined, signal)
}

export function createRemediationConnection(input: RemediationConnectionInput): Promise<RemediationConnection> {
  return request('POST', '/api/v1/admin/remediation/connections', input)
}

export function updateRemediationConnection(id: string, input: RemediationConnectionInput): Promise<RemediationConnection> {
  return request('PATCH', `/api/v1/admin/remediation/connections/${encodeURIComponent(id)}`, input)
}

export function listPlaybooks(signal?: AbortSignal): Promise<PlaybookList> {
  return request('GET', '/api/v1/optimization/playbooks', undefined, signal)
}

export function registerPlaybook(definition: unknown): Promise<PlaybookInfo> {
  return request('POST', '/api/v1/optimization/playbooks', definition)
}

export function retirePlaybook(id: string): Promise<void> {
  return request('POST', `/api/v1/optimization/playbooks/${encodeURIComponent(id)}/retire`)
}

export function getPlaybookMappings(signal?: AbortSignal): Promise<PlaybookMappings> {
  return request('GET', '/api/v1/optimization/playbook-mappings', undefined, signal)
}

export function setPlaybookMappings(mappings: PlaybookMappings): Promise<PlaybookMappings> {
  return request('PUT', '/api/v1/optimization/playbook-mappings', mappings)
}