import { apiRequest } from './api'
import type { components } from './portal.api.gen'

export type MemberStatus = components['schemas']['MemberStatus']
export type MemberPoolStatus = components['schemas']['MemberPoolStatus']
export type MemberCaller = components['schemas']['MemberCaller']
export type MemberAccessLevel = components['schemas']['MemberAccessLevel']
export type MemberModel = components['schemas']['MemberModel']
export type PortalActivityPage = components['schemas']['ActivityPage']
export type PortalActivityEvent = components['schemas']['ActivityEvent']
export type PortalUsageReport = components['schemas']['UsageReport']
export type PortalSharedUsageReport = components['schemas']['SharedUsageReport']
export type PortalUsageGroupBy = components['schemas']['PortalUsageGroupBy']
export type PortalUsageRange = components['schemas']['UsageRange']
export type PortalUserBudget = components['schemas']['UserBudget']
export type CreateAPIKeyResponse = components['schemas']['CreateAPIKeyResponse']

export function getMyStatus(signal?: AbortSignal): Promise<MemberStatus> {
  return apiRequest<MemberStatus>('GET', '/me/status', undefined, signal)
}

export interface PortalActivityQuery {
  client?: string
  model?: string
  kind?: string
  endpoint?: string
  result?: 'all' | 'ok' | 'denied' | 'error'
  reason?: string
  since?: string
  until?: string
  before?: number
  after?: number
  sort?: 'newest' | 'oldest' | 'duration_desc'
  limit?: number
}

export function listMyActivity(
  query: PortalActivityQuery,
  signal?: AbortSignal,
): Promise<PortalActivityPage> {
  const params = new URLSearchParams()
  if (query.client) params.set('client', query.client)
  if (query.model) params.set('model', query.model)
  if (query.kind) params.set('kind', query.kind)
  if (query.endpoint) params.set('endpoint', query.endpoint)
  if (query.result && query.result !== 'all') params.set('result', query.result)
  if (query.reason) params.set('reason', query.reason)
  if (query.since) params.set('since', query.since)
  if (query.until) params.set('until', query.until)
  if (query.before !== undefined) params.set('before', String(query.before))
  if (query.after !== undefined) params.set('after', String(query.after))
  if (query.sort && query.sort !== 'newest') params.set('sort', query.sort)
  if (query.limit !== undefined) params.set('limit', String(query.limit))
  const qs = params.toString()
  return apiRequest<PortalActivityPage>('GET', `/me/activity${qs ? `?${qs}` : ''}`, undefined, signal)
}

export function getMyActivity(id: number, signal?: AbortSignal): Promise<PortalActivityEvent> {
  return apiRequest<PortalActivityEvent>('GET', `/me/activity/${id}`, undefined, signal)
}

export interface PortalUsageQuery {
  range?: PortalUsageRange
  group_by?: PortalUsageGroupBy
  client?: string
  model?: string
  kind?: string
  endpoint?: string
  stream?: boolean
  tz_offset_minutes?: number
}

export function getMyUsage(
  query: PortalUsageQuery,
  signal?: AbortSignal,
): Promise<PortalUsageReport> {
  const params = new URLSearchParams()
  if (query.range) params.set('range', query.range)
  if (query.group_by) params.set('group_by', query.group_by)
  if (query.client) params.set('client', query.client)
  if (query.model) params.set('model', query.model)
  if (query.kind) params.set('kind', query.kind)
  if (query.endpoint) params.set('endpoint', query.endpoint)
  if (query.stream !== undefined) params.set('stream', String(query.stream))
  if (query.tz_offset_minutes !== undefined) params.set('tz_offset_minutes', String(query.tz_offset_minutes))
  const qs = params.toString()
  return apiRequest<PortalUsageReport>('GET', `/me/usage${qs ? `?${qs}` : ''}`, undefined, signal)
}

export function getPortalSharedUsage(
  range: PortalUsageRange,
  signal?: AbortSignal,
  tzOffsetMinutes?: number,
): Promise<PortalSharedUsageReport> {
  const params = new URLSearchParams()
  params.set('range', range)
  if (tzOffsetMinutes !== undefined) {
    params.set('tz_offset_minutes', String(tzOffsetMinutes))
  }
  return apiRequest<PortalSharedUsageReport>('GET', `/shared/usage?${params.toString()}`, undefined, signal)
}

export function cancelMyRequest(id: number): Promise<void> {
  return apiRequest<void>('DELETE', `/me/requests/${encodeURIComponent(String(id))}`)
}

export function createMyAPIKey(name: string): Promise<CreateAPIKeyResponse> {
  return apiRequest<CreateAPIKeyResponse>('POST', '/me/keys', { name })
}

export function revokeMyAPIKey(id: string): Promise<void> {
  return apiRequest<void>('DELETE', `/me/keys/${encodeURIComponent(id)}`)
}
