import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import test from 'node:test'
import { clients, endpoints, failure, signIn } from '../src/api.ts'
import { translate } from '../src/i18n.ts'
import { clientName, contextSize, rate } from '../src/models.ts'

const location = { origin: 'https://quota.example', pathname: '/edge/v0/resource/plugins/freetier/connect' }
const { api, base } = endpoints(location)
const key = 'qh-member-' + 'a'.repeat(64)
const token = 'qh-session-' + 'b'.repeat(64)
const signal = new AbortController().signal
const login = { token, expires_in: 900 }
const choice = { client: 'api', model: 'model/1+2' }
const model = { id: choice.model, sources: ['a'], context_length: 8192, tools: true, images: false, min_rate: 0, max_rate: 1 }
const profile = { display_name: '成员', base_url: base, models: [model] }
const snippet = { id: 'api', model: choice.model, base_url: base, filename: 'request.sh', instructions: '', content: 'curl' }

function fixture(t, handle) {
  const previous = globalThis.fetch
  const calls = []
  const expired = []
  globalThis.window = { location }
  globalThis.fetch = async (url, init) => {
    const [route, search] = url.slice(api.length + 1).split('?')
    calls.push({ route, query: new URLSearchParams(search), init })
    assert.equal(url.startsWith(api + '/'), true)
    assert.doesNotMatch(url, /qh-(member|session)-/)
    assert.equal(init.cache, 'no-store')
    assert.equal(init.credentials, 'omit')
    assert.equal(init.redirect, 'error')
    assert.equal(init.mode, 'same-origin')
    assert.equal(init.referrerPolicy, 'no-referrer')
    assert.equal(init.headers['X-Quota-Hub-Base'], base)
    assert.ok(init.headers.Authorization === 'Bearer ' + (route === 'login' ? key : token))
    const answer = await handle(route, init)
    return answer instanceof Response ? answer : Response.json(answer)
  }
  t.after(() => {
    globalThis.fetch = previous
    delete globalThis.window
  })
  return { calls, expired, start: () => signIn(key, signal, code => expired.push(code)) }
}

const hasCode = code => error => failure(error) === code

test('从当前部署推导地址，保留反向代理子路径', () => {
  assert.equal(base, 'https://quota.example/edge/v1')
  assert.equal(api, location.origin + location.pathname)
  assert.deepEqual(endpoints({ ...location, pathname: location.pathname + '/' }), { api, base })
  assert.equal(endpoints({ ...location, pathname: '/' }).base, 'https://quota.example/v1')
})

test('仅登录使用原始 Key，导出和验证指引携带当前模型、客户端和语言', async t => {
  const answers = { login, me: profile, export: snippet, verify: snippet, logout: {} }
  const { start, calls } = fixture(t, route => answers[route])
  await assert.rejects(signIn('invalid', signal, assert.fail), hasCode('invalid_key'))
  assert.equal(calls.length, 0)
  const session = await start()
  assert.deepEqual(await session.profile(signal), profile)
  assert.deepEqual(await session.preview(choice, 'en', signal), snippet)
  assert.deepEqual(await session.verificationGuide(choice.model, 'zh', signal), snippet)
  await session.verificationGuide(choice.model, 'en', signal)
  session.close()
  session.close()
  await assert.rejects(session.profile(signal), hasCode('session_expired'))
  assert.deepEqual(calls.map(c => c.route), ['login', 'me', 'export', 'verify', 'verify', 'logout'])
  assert.deepEqual(Object.fromEntries(calls[2].query), { ...choice, lang: 'en' })
  assert.deepEqual(Object.fromEntries(calls[3].query), { ...choice, lang: 'zh' })
  assert.deepEqual(Object.fromEntries(calls[4].query), { ...choice, lang: 'en' })
  assert.ok(calls.every(call => call.init.method === undefined && !('X-Quota-Hub-Verify' in call.init.headers)))
})

test('拒绝畸形登录、跨模型片段、密钥回显、错误文件名和不可显示的数据', async t => {
  let data = null
  const { start } = fixture(t, () => data)
  for (data of [{ token: key, expires_in: 900 }, { token, expires_in: -1 }, { token: [token], expires_in: 1 }]) {
    await assert.rejects(start(), hasCode('load_failed'))
  }
  data = login
  const session = await start()
  for (const patch of [{ content: key }, { content: token }, { id: 'magpie' }, { model: 'other' },
    { base_url: 'https://wrong.example' }, { filename: '../a.sh' }, { fields: [{}] }, { instructions: {} }]) {
    data = { ...snippet, ...patch }
    await assert.rejects(session.preview(choice, 'en', signal), hasCode('load_failed'))
    await assert.rejects(session.verificationGuide(choice.model, 'en', signal), hasCode('load_failed'))
  }
  data = { ...profile, models: [{ ...model, min_rate: '0' }] }
  await assert.rejects(session.profile(signal), hasCode('load_failed'))
  data = { ok: true, latency_ms: -1 }
  await assert.rejects(session.verificationGuide(choice.model, 'en', signal), hasCode('load_failed'))
})

test('中英文使用同一状态码，限流和超时可重试，拒绝回显未知错误原文', async t => {
  let status, code
  const { start, expired } = fixture(t, route => route === 'login' ? login :
    Response.json({ code, private: key }, { status }))
  const session = await start()
  for (const [httpCode, reason, expected] of [
    [429, '', 'rate_limited'], [504, '', 'timeout'], [402, '', 'quota_exhausted'],
    [403, 'model_unavailable', 'model_unavailable'], [502, 'private', 'load_failed'],
  ]) {
    status = httpCode
    code = reason
    await assert.rejects(session.verificationGuide(choice.model, 'en', signal), hasCode(expected))
    assert.ok(translate('zh')(expected))
    assert.ok(translate('en')(expected))
    assert.notEqual(translate('zh')(expected), translate('en')(expected))
  }
  assert.deepEqual(expired, [])
})

test('会话失效或成员停用时中断在途导出，清理仅执行一次', async t => {
  let reason
  let release
  const { start, expired, calls } = fixture(t, route => {
    if (route === 'login') return login
    if (route === 'export') return new Promise(resolve => { release = resolve })
    if (route === 'me') return Response.json({ code: reason }, { status: reason === 'session_expired' ? 401 : 403 })
    return {}
  })
  for (reason of ['disabled', 'revoked', 'session_expired']) {
    const session = await start()
    const preview = session.preview(choice, 'zh', signal)
    const pending = calls.at(-1)
    await assert.rejects(session.profile(signal), hasCode(reason))
    assert.equal(pending.init.signal.aborted, true)
    release(snippet)
    await assert.rejects(preview, hasCode('session_expired'))
    session.close()
    assert.equal(expired.at(-1), reason)
  }
  assert.equal(calls.filter(c => c.route === 'logout').length, 3)
  assert.equal(expired.length, 3)
})

test('中英文文案表键完整，页面静态引用均有对应词条', () => {
  const source = readFileSync(new URL('../src/i18n.ts', import.meta.url), 'utf8')
  const entries = [...source.matchAll(/^\s*([A-Za-z0-9_]+): \['((?:[^'\\]|\\.)*)', '((?:[^'\\]|\\.)*)'\],$/gm)]
  assert.ok(entries.length > 60, '词条解析逻辑可能失效')
  const keys = new Set()
  for (const [, key, zh, en] of entries) {
    keys.add(key)
    assert.ok(zh.trim() && en.trim(), `${key} 缺少中文或英文`)
    assert.notEqual(zh, en, `${key} 中英文未区分`)
  }
  const used = new Set()
  for (const file of readdirSync(new URL('../src/', import.meta.url))) {
    if (!file.endsWith('.tsx')) continue
    const code = readFileSync(new URL('../src/' + file, import.meta.url), 'utf8')
    for (const match of code.matchAll(/\bt\('([a-zA-Z0-9_]+)'\)/g)) used.add(match[1])
  }
  assert.ok(used.size > 20, '页面 t() 扫描逻辑可能失效')
  for (const key of used) assert.ok(keys.has(key), `页面引用了未定义词条 ${key}`)
})

test('仅明确数值零为免费，混池与小倍率不丢失信息', () => {
  const zh = translate('zh')
  const en = translate('en')
  const label = (min_rate, max_rate, t = zh) => rate({ min_rate, max_rate }, t).label
  assert.equal(label(0, 0), '0.00X 免费')
  assert.equal(label(null, null), '倍率未知')
  assert.equal(label(0, null, en), 'Unknown rate')
  assert.equal(label(0, 1), '0.00X – 1.00X')
  assert.equal(label(0.001, 0.001), '0.001X')
  assert.equal(label(0.015, 0.015), '0.015X')
  assert.equal(label(NaN, 1), '倍率未知')
  assert.equal(contextSize(131072, en), '128K context')
  assert.equal(contextSize(0, zh), '上下文未知')
  assert.deepEqual(clients.map(client => clientName(client, zh)),
    ['OpenCode 2.x', 'Cherry Studio', 'cc-switch', 'Magpie', '直接 API'])
})
