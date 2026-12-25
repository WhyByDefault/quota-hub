export interface Diagnostic {
  upstream_status: number | null
  upstream_code: string | null
  category?: string
  action: string
  summary: string
}
export interface Status {
  status: string
  cooldown_stage: number
  next_probe_at: string | null
  manual_reason?: string
  check_phase?: string
  check_quota?: string
  last_error: Diagnostic | null
  last_self_check: { at: string; quota: string; result: string; host_cooldown_reset?: string } | null
}
export interface Account extends Status {
  account_id: string
  vendor_id: string
  models: (Status & { model_id: string })[]
}
interface Alias {
  alias: string
  alias_id: string
  available_channels: number
  unknown_channels: number
  checking_channels: number
  channels: number
}
export interface Snapshot { schema_version: number; accounts: Account[]; aliases: Alias[] }
export interface History { records: (Diagnostic & { channel_id: string; request_id: string; occurred_at: string })[] }
export interface Settings {
  max_minutes: number
  recovery: boolean
  alerts: boolean
  smtp_configured: boolean
  webhook_configured: boolean
}

export function counts(rows: Status[]) {
  rows = rows.filter(row => row.status !== 'disabled')
  const healthy = rows.filter(row => row.status === 'healthy').length
  const cooling = rows.filter(row => ['cooling_down', 'half_open'].includes(row.status)).length
  const manual = rows.filter(row => row.status === 'manual_required').length
  return { healthy, cooling, manual, total: rows.length, angle: rows.length ? healthy * 360 / rows.length : 0 }
}

export function outage(alias: Alias) {
  return alias.channels > 0 && !alias.available_channels && !alias.unknown_channels && !alias.checking_channels
}

export function currentCheck(row: Status) {
  const last = row.last_self_check
  // 兼容旧快照中遗留的故障前成功记录。
  if (row.manual_reason === 'reauthenticate' && last?.quota === 'ok' && last.result === 'passed' &&
      last.host_cooldown_reset !== 'unavailable') return null
  return last
}

export function checks(row: Status) {
  if (row.status === 'checking') {
    if (row.check_phase === 'confirming') return [row.check_quota ?? 'ok', 'passed']
    if (row.check_phase === 'connectivity') return [row.check_quota ?? 'ok', 'checking']
    return ['checking', 'waiting']
  }
  const last = currentCheck(row)
  if (!last) return ['not_checked', 'not_checked']
  return [last.quota, ['ok', 'unsupported'].includes(last.quota) ? last.result : 'not_checked']
}

export function validWebhook(value: string) {
  try {
    const url = new URL(value.trim())
    return url.protocol === 'https:' && !url.username && !url.password && !url.hash && !!url.hostname
  } catch { return false }
}

export function management(key: string, expire: () => void) {
  const controller = new AbortController()
  const prefix = location.pathname.split('/v0/resource/plugins/')[0]
  const base = location.origin + prefix + '/v0/management/plugins/freetier/'
  function close() {
    controller.abort()
    key = ''
  }
  async function request<T>(route: 'health' | 'health/recheck' | 'health/settings' | 'health/test' | 'upstream-errors', body?: object, signal?: AbortSignal): Promise<T> {
    if (!key || /^qh-(member|session)-/i.test(key)) throw Error()
    const response = await fetch(base + route, {
      method: body ? 'POST' : 'GET', body: body && JSON.stringify(body),
      headers: { Authorization: 'Bearer ' + key, 'Content-Type': 'application/json' },
      signal: AbortSignal.any([controller.signal, AbortSignal.timeout(35000), ...(signal ? [signal] : [])]),
      mode: 'same-origin', redirect: 'error', cache: 'no-store', credentials: 'omit', referrerPolicy: 'no-referrer',
    })
    if (response.status === 401 || response.status === 403) {
      close()
      expire()
    }
    if (!response.ok) throw Error()
    const data = await response.json()
    if (!data || typeof data !== 'object' || controller.signal.aborted) throw Error()
    return data
  }
  async function snapshot(signal?: AbortSignal) {
    const result = await request<Snapshot>('health', undefined, signal)
    if (result.schema_version !== 1 || !Array.isArray(result.accounts) || !Array.isArray(result.aliases) ||
      !result.accounts.every(a => a && /^[a-f0-9]{64}$/.test(a.account_id) && Array.isArray(a.models))) throw Error()
    return result
  }
  return { close, request, snapshot }
}
export type Client = ReturnType<typeof management>
