import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { checks, counts, management, outage, validWebhook } from '../src/health.ts'

test('可用比例与圆环同源，自检中不计入正常', () => {
  assert.equal(counts([]).angle, 0)
  const rows = ['healthy', 'cooling_down', 'checking'].map(status => ({ status }))
  assert.deepEqual(counts(rows), { total: 3, healthy: 1, manual: 0, cooling: 1, angle: 120 })
  rows[2].status = 'healthy'
  assert.equal(counts(rows).angle, 240)
  const alias = { channels: 2, available_channels: 0, unknown_channels: 0, checking_channels: 0 }
  assert.ok(outage(alias))
  assert.ok(!outage({ ...alias, checking_channels: 1 }))
  assert.ok(!outage({ ...alias, unknown_channels: 1 }))
})

test('自检失败或等待确认时不从历史成功记录推断恢复', () => {
  const row = { status: 'checking', manual_reason: 'reauthenticate', last_self_check: { quota: 'ok', result: 'passed' } }
  assert.deepEqual(checks(row), ['checking', 'waiting'])
  assert.deepEqual(checks({ ...row, check_phase: 'connectivity' }), ['ok', 'checking'])
  assert.deepEqual(checks({ ...row, check_phase: 'confirming' }), ['ok', 'passed'])
  assert.equal(counts([row]).healthy, 0)
  for (const quota of ['failed', 'exhausted', 'ok']) {
    assert.deepEqual(checks({ status: 'manual_required', last_self_check: { quota, result: 'failed' } }),
      [quota, quota === 'ok' ? 'failed' : 'not_checked'])
  }
})

test('Webhook 仅接受有效 HTTPS 地址', () => {
  assert.ok(validWebhook('https://example.invalid/notify'))
  for (const url of ['http://example.invalid', 'bad', 'https://name@example.invalid', 'https://example.invalid/#x']) {
    assert.ok(!validWebhook(url))
  }
})

test('成员身份不请求管理接口，管理会话失效后不再轮询', async t => {
  globalThis.location = { origin: 'https://example.invalid', pathname: '/path/v0/resource/plugins/freetier/console' }
  t.after(() => delete globalThis.location)
  let expired = false
  const mock = t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, 'https://example.invalid/path/v0/management/plugins/freetier/health')
    assert.equal(init.cache, 'no-store')
    assert.equal(init.redirect, 'error')
    assert.equal(init.credentials, 'omit')
    return new Response(null, { status: 401 })
  })
  for (const kind of ['member', 'session']) {
    await assert.rejects(management('qh-' + kind + '-' + 'a'.repeat(64), () => {}).snapshot())
  }
  assert.equal(mock.mock.calls.length, 0)
  const client = management('fixture', () => { expired = true })
  await assert.rejects(client.snapshot())
  assert.equal(expired, true)
  await assert.rejects(client.snapshot())
  assert.equal(mock.mock.calls.length, 1)
})

test('401 故障前的历史成功不代表恢复，只有本次宿主未确认才显示通过', () => {
  for (const host_cooldown_reset of [undefined, 'cleared', 'unavailable']) {
    const row = { status: 'manual_required', manual_reason: 'reauthenticate',
      last_self_check: { quota: 'ok', result: 'passed', host_cooldown_reset } }
    assert.deepEqual(checks(row), host_cooldown_reset === 'unavailable' ? ['ok', 'passed'] : ['not_checked', 'not_checked'])
  }
  assert.deepEqual(checks({ manual_reason: 'reauthenticate',
    last_self_check: { quota: 'unsupported', result: 'passed', host_cooldown_reset: 'cleared' } }), ['unsupported', 'passed'])
  assert.equal(counts([{ status: 'healthy' }, { status: 'disabled' }]).angle, 360)
  assert.ok(validWebhook('   https://example.invalid/test   '))
})

test('通知表单和成员配置使用独立布局', () => {
  const css = readFileSync(new URL('../src/style.css', import.meta.url), 'utf8')
  assert.match(css, /\.setting-fields\s*\{[^}]*display:\s*grid/)
  assert.doesNotMatch(css, /\.fields\s*\{[^}]*display:\s*grid/)
})
