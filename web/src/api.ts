import type { components } from './api.gen'

export type Status = components['schemas']['Status']
export type PoolStatus = components['schemas']['PoolStatus']
export type Upstream = components['schemas']['Upstream']
export type User = components['schemas']['User']
export type Client = components['schemas']['Client']
export type Model = components['schemas']['Model']
export type ModelAccess = components['schemas']['ModelAccess']
export type UserModelAccessRule = components['schemas']['UserModelAccessRule']
export type ModelKind = components['schemas']['ModelKind']
export type ModelScores = components['schemas']['ModelScores']
export type ActiveRequest = components['schemas']['ActiveRequest']
export type UserAccessLevel = components['schemas']['UserAccessLevel']
export type WaitReason = components['schemas']['WaitReason']
export type QueuedRequest = components['schemas']['QueuedRequest']
export type Maintenance = components['schemas']['Maintenance']
export type ActivityPage = components['schemas']['ActivityPage']
export type ActivityEvent = components['schemas']['ActivityEvent']
export type ConfigSummary = components['schemas']['ConfigSummary']
export type ErrorPayload = components['schemas']['Error']
export type UsageRange = components['schemas']['UsageRange']
export type UsageGroupBy = components['schemas']['UsageGroupBy']
export type UsageReport = components['schemas']['UsageReport']
export type SharedUsageReport = components['schemas']['SharedUsageReport']
export type ModelUsage = components['schemas']['ModelUsage']
export type UserUsage = components['schemas']['UserUsage']
export type KindUsage = components['schemas']['KindUsage']
export type DenialUsage = components['schemas']['DenialUsage']
export type ClientUsage = components['schemas']['ClientUsage']
export type EndpointUsage = components['schemas']['EndpointUsage']
export type UpstreamUsage = components['schemas']['UpstreamUsage']
export type ErrorUsage = components['schemas']['ErrorUsage']
export type UsageRecords = components['schemas']['UsageRecords']
export type UserBudget = components['schemas']['UserBudget']
export type BudgetRelease = components['schemas']['BudgetRelease']
export type ConfigUpstream = components['schemas']['ConfigUpstream']
export type ConfigPool = components['schemas']['ConfigPool']
export type ConfigBudget = components['schemas']['ConfigBudget']
export type ConfigUser = components['schemas']['ConfigUser']
export type ModelDetails = components['schemas']['ModelDetails']
export type ClientWithKey = components['schemas']['ClientWithKey']
export type UserCreate = components['schemas']['UserCreate']
export type UserUpdate = components['schemas']['UserUpdate']
export type UpstreamCreate = components['schemas']['UpstreamCreate']
export type UpstreamUpdate = components['schemas']['UpstreamUpdate']
export type UpstreamTest = components['schemas']['UpstreamTest']
export type UpstreamTestResult = components['schemas']['UpstreamTestResult']
export type PoolRequest = components['schemas']['PoolRequest']
export type BudgetRequest = components['schemas']['BudgetRequest']
export type Announcement = components['schemas']['Announcement']
export type AnnouncementRequest = components['schemas']['AnnouncementRequest']

type Created = components['schemas']['CreatedObject']

export class APIError extends Error {
  status: number
  code: string

  constructor(status: number, code: string, message: string) {
    super(message)
    this.name = 'APIError'
    this.status = status
    this.code = code
  }
}

export async function apiRequest<T = void>(
  method: string,
  path: string,
  body?: unknown,
  signal?: AbortSignal,
): Promise<T> {
  const headers: Record<string, string> = {}
  const init: RequestInit = { method, headers, signal }

  if (body !== undefined) {
    headers['Content-Type'] = 'application/json'
    init.body = JSON.stringify(body)
  }

  const res = await fetch(`/api/v1${path}`, init)
  if (res.status === 204) {
    return undefined as T
  }

  const contentType = res.headers.get('content-type') || ''
  if (!res.ok) {
    if (contentType.includes('application/json')) {
      try {
        const data = (await res.json()) as Partial<ErrorPayload>
        if (data.error?.message) {
          throw new APIError(res.status, data.error.code || 'error', data.error.message)
        }
      } catch (err) {
        if (err instanceof APIError) {
          throw err
        }
      }
    }
    const text = await res.text().catch(() => '')
    throw new APIError(res.status, 'error', text.trim() || res.statusText || `HTTP ${res.status}`)
  }

  if (contentType.includes('application/json')) {
    return (await res.json()) as T
  }

  return (await res.text()) as T
}

export function getStatus(signal?: AbortSignal): Promise<Status> {
  return apiRequest<Status>('GET', '/status', undefined, signal)
}

export function getConfig(signal?: AbortSignal): Promise<ConfigSummary> {
  return apiRequest<ConfigSummary>('GET', '/config', undefined, signal)
}

export function revokeClientKey(id: string): Promise<void> {
  return apiRequest('DELETE', `/clients/${encodeURIComponent(id)}`)
}

export function deleteUser(id: string): Promise<void> {
  return apiRequest('DELETE', `/users/${encodeURIComponent(id)}`)
}

const path = (collection: string, id: string) => `/${collection}/${encodeURIComponent(id)}`

export function createUser(body: UserCreate): Promise<Created> {
  return apiRequest<Created>('POST', '/users', body)
}

export function updateUser(id: string, body: UserUpdate): Promise<void> {
  return apiRequest('PATCH', path('users', id), body)
}

export function createClient(userId: string, name: string): Promise<ClientWithKey> {
  return apiRequest<ClientWithKey>('POST', `${path('users', userId)}/clients`, { name })
}

export function testUpstream(body: UpstreamTest, signal?: AbortSignal): Promise<UpstreamTestResult> {
  return apiRequest<UpstreamTestResult>('POST', '/upstreams/test', body, signal)
}

export function createUpstream(body: UpstreamCreate): Promise<Created> {
  return apiRequest<Created>('POST', '/upstreams', body)
}

export function updateUpstream(id: string, body: UpstreamUpdate): Promise<void> {
  return apiRequest('PATCH', path('upstreams', id), body)
}

export function deleteUpstream(id: string): Promise<void> {
  return apiRequest('DELETE', path('upstreams', id))
}

export function setPool(id: string, body: PoolRequest): Promise<void> {
  return apiRequest('PUT', path('pools', id), body)
}

export function setPoolCapacity(id: string, maxConcurrentRequests: number, queueTimeout: string): Promise<void> {
  return apiRequest('PUT', `${path('pools', id)}/capacity`, {
    max_concurrent_requests: maxConcurrentRequests,
    queue_timeout: queueTimeout,
  })
}

export function resetPoolCapacity(id: string): Promise<void> {
  return apiRequest('DELETE', `${path('pools', id)}/capacity`)
}

export function setBudget(id: string, body: BudgetRequest): Promise<void> {
  return apiRequest('PUT', path('budgets', id), body)
}

export function deleteBudget(id: string): Promise<void> {
  return apiRequest('DELETE', path('budgets', id))
}

export function createAnnouncement(announcement: AnnouncementRequest): Promise<{ id: string }> {
  return apiRequest('POST', '/announcements', announcement)
}

export function updateAnnouncement(id: string, announcement: AnnouncementRequest): Promise<void> {
  return apiRequest('PUT', path('announcements', id), announcement)
}

export function deleteAnnouncement(id: string): Promise<void> {
  return apiRequest('DELETE', path('announcements', id))
}

export function setModelDetails(model: string, details: ModelDetails): Promise<void> {
  return apiRequest('PUT', '/models/details', { model, details })
}

export interface ActivityQuery {
  user?: string
  client?: string
  model?: string
  kind?: string
  endpoint?: string
  result?: 'all' | 'ok' | 'denied' | 'error'
  reason?: string
  since?: string
  until?: string
  sort?: 'newest' | 'oldest' | 'duration_desc'
  before?: number
  after?: number
  limit?: number
}

export function listActivity(query: ActivityQuery, signal?: AbortSignal): Promise<ActivityPage> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== '') {
      params.set(key, String(value))
    }
  }
  const qs = params.toString()
  return apiRequest<ActivityPage>('GET', qs ? `/activity?${qs}` : '/activity', undefined, signal)
}

export function getActivity(id: number, signal?: AbortSignal): Promise<ActivityEvent> {
  return apiRequest<ActivityEvent>('GET', `/activity/${encodeURIComponent(String(id))}`, undefined, signal)
}

export interface UsageQueryParams {
  range: UsageRange
  group_by: UsageGroupBy
  user?: string
  client?: string
  model?: string
  kind?: string
  endpoint?: string
  stream?: boolean
  tz_offset_minutes?: number
}

export function getUsage(query: UsageQueryParams, signal?: AbortSignal): Promise<UsageReport> {
  const params = new URLSearchParams()
  for (const [key, value] of Object.entries(query)) {
    if (value !== undefined && value !== '') {
      params.set(key, String(value))
    }
  }
  return apiRequest<UsageReport>('GET', `/usage?${params.toString()}`, undefined, signal)
}

export function getSharedUsage(
  range: UsageRange,
  user?: string,
  signal?: AbortSignal,
  tzOffsetMinutes?: number,
): Promise<SharedUsageReport> {
  const params = new URLSearchParams({ range })
  if (user) {
    params.set('user', user)
  }
  if (tzOffsetMinutes !== undefined) {
    params.set('tz_offset_minutes', String(tzOffsetMinutes))
  }
  return apiRequest<SharedUsageReport>('GET', `/shared/usage?${params.toString()}`, undefined, signal)
}
