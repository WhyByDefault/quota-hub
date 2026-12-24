import type { Language, Message } from './i18n.ts'

export const clients = ['opencode', 'cherry-studio', 'cc-switch', 'magpie', 'api'] as const
export type Client = typeof clients[number]
export interface Model {
  id: string
  sources: string[]
  context_length: number
  images: boolean
  tools: boolean
  min_rate: number | null
  max_rate: number | null
}
export interface Profile {
  display_name: string
  base_url: string
  models: Model[]
}
export interface Selection { client: Client; model: string }
export interface Snippet {
  id: Client
  model: string
  base_url: string
  instructions: string
  filename: string
  content: string
  fields?: { label: string; value: string; copyable: boolean }[]
}
export interface Verification { ok: true; latency_ms: number }

const signedOut = ['invalid_key', 'session_expired', 'disabled', 'revoked', 'unavailable', 'forbidden'] as const
const errors = [...signedOut, 'bad_request', 'load_failed', 'verify_failed', 'manual_verification', 'model_unavailable',
  'quota_exhausted', 'rate_limited', 'timeout'] as const satisfies readonly Message[]
export type Failure = typeof errors[number]

class RequestError extends Error {
  readonly code: Failure
  constructor(code: Failure) {
    super(code)
    this.code = code
  }
}

export function failure(error: unknown): Failure {
  return error instanceof RequestError ? error.code : 'load_failed'
}

function statusCode(status: number, body: unknown, fallback: Failure): Failure {
  const code = body && typeof body === 'object' && 'code' in body ? body.code : null
  if (status === 401 && code !== 'invalid_key') return 'session_expired'
  if (status === 403 && code !== 'model_unavailable' && code !== 'revoked' && code !== 'disabled') return 'forbidden'
  const known = errors.find(item => item === code)
  if (known) return known
  if (status === 408 || status === 504) return 'timeout'
  if (status === 429) return 'rate_limited'
  if (status === 402) return 'quota_exhausted'
  return fallback
}

const suffix = '/v0/resource/plugins/freetier/connect'

export function endpoints(location: Pick<Location, 'origin' | 'pathname'>) {
  const path = location.pathname.replace(/\/$/, '')
  const prefix = path.endsWith(suffix) ? path.slice(0, -suffix.length) : ''
  return { api: location.origin + prefix + suffix, base: location.origin + prefix + '/v1' }
}

type Endpoint = 'login' | 'me' | 'export' | 'verify' | 'logout'
type Query = { client: Client; model: string; lang?: Language }

async function request<T>(route: Endpoint, token: string, signal: AbortSignal, query?: Query, sequence?: number): Promise<T> {
  const { api, base } = endpoints(window.location)
  const search = query ? '?' + new URLSearchParams(query) : ''
  const headers: Record<string, string> = { Authorization: 'Bearer ' + token, 'X-Quota-Hub-Base': base }
  if (sequence) headers['X-Quota-Hub-Verify'] = String(sequence)
  const timeout = AbortSignal.timeout(route === 'verify' ? 25000 : 12000)
  const fallback = route === 'verify' ? 'verify_failed' : 'load_failed'
  try {
    const response = await fetch(api + '/' + route + search, {
      mode: 'same-origin', cache: 'no-store', credentials: 'omit', redirect: 'error',
      referrerPolicy: 'no-referrer', headers, signal: AbortSignal.any([signal, timeout]),
    })
    const data = await response.json().catch(() => null)
    if (!response.ok) throw new RequestError(statusCode(response.status, data, fallback))
    if (!data || typeof data !== 'object') throw new RequestError(fallback)
    return data
  } catch (error) {
    if (error instanceof RequestError) throw error
    throw new RequestError(timeout.aborted ? 'timeout' : fallback)
  }
}

function validModel(model: Model) {
  return model && typeof model.id === 'string' && model.id.length > 0 &&
    Array.isArray(model.sources) && model.sources.every(source => typeof source === 'string') &&
    Number.isFinite(model.context_length) && typeof model.images === 'boolean' && typeof model.tools === 'boolean' &&
    [model.min_rate, model.max_rate].every(value => value === null || (Number.isFinite(value) && value >= 0))
}

// 原始 Key 仅用于这一次登录。后续请求持有短期会话，不读写浏览器存储。
export async function signIn(key: string, signal: AbortSignal, onExpired: (reason: Failure) => void) {
  if (!/^qh-member-[a-f0-9]{64}$/.test(key)) throw new RequestError('invalid_key')
  const result = await request<{ token: string; expires_in: number }>('login', key, signal)
  if (typeof result.token !== 'string' || !/^qh-session-[a-f0-9]{64}$/.test(result.token) ||
      !Number.isSafeInteger(result.expires_in) || result.expires_in <= 0 || result.expires_in > 900) {
    throw new RequestError('load_failed')
  }
  return createSession(result.token, result.expires_in, onExpired)
}

function createSession(token: string, seconds: number, onExpired: (reason: Failure) => void) {
  const lifetime = new AbortController()
  let sequence = 0
  const expiresAt = Date.now() + seconds * 1000
  const close = () => {
    if (!token) return
    lifetime.abort()
    void request('logout', token, new AbortController().signal).catch(() => {})
    token = ''
  }
  async function read<T>(route: Endpoint, signal: AbortSignal, query?: Query): Promise<T> {
    try {
      if (!token || Date.now() >= expiresAt) throw new RequestError('session_expired')
      const response = await request<T>(route, token, AbortSignal.any([lifetime.signal, signal]), query,
        route === 'verify' ? ++sequence : undefined)
      if (lifetime.signal.aborted || Date.now() >= expiresAt) throw new RequestError('session_expired')
      return response
    } catch (error) {
      const reason = failure(error)
      if (!lifetime.signal.aborted && signedOut.some(code => code === reason)) {
        close()
        onExpired(reason)
      }
      throw error
    }
  }
  return {
    close, expiresAt,
    async profile(signal: AbortSignal) {
      const data = await read<Profile>('me', signal)
      if (data.base_url !== endpoints(window.location).base || typeof data.display_name !== 'string' ||
          !Array.isArray(data.models) || !data.models.every(validModel)) throw new RequestError('load_failed')
      return data
    },
    async preview(selection: Selection, lang: Language, signal: AbortSignal) {
      const data = await read<Snippet>('export', signal, { client: selection.client, model: selection.model, lang })
      if (data.id !== selection.client || data.model !== selection.model ||
          data.base_url !== endpoints(window.location).base || typeof data.content !== 'string' || !data.content ||
          typeof data.filename !== 'string' || !/^[a-z0-9-]+\.(json|txt|sh)$/.test(data.filename) ||
          typeof data.instructions !== 'string' || /qh-(member|session)-[a-f0-9]{64}/i.test(JSON.stringify(data)) ||
          (data.fields !== undefined && (!Array.isArray(data.fields) || !data.fields.every(field =>
            field && typeof field.label === 'string' && typeof field.value === 'string' && typeof field.copyable === 'boolean')))) {
        throw new RequestError('load_failed')
      }
      return data
    },
    async verify(selection: Selection, signal: AbortSignal) {
      const data = await read<Verification>('verify', signal, { client: selection.client, model: selection.model })
      if (data.ok !== true || !Number.isFinite(data.latency_ms) || data.latency_ms < 0) throw new RequestError('verify_failed')
      return data
    },
  }
}

export type Session = ReturnType<typeof createSession>
