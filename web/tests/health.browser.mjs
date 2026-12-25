import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { after, before, test } from 'node:test'

const require = createRequire(import.meta.url)
const { chromium } = require(process.env.PLAYWRIGHT_MODULE || 'playwright-core')
let browser
before(async () => {
  browser = await chromium.launch({
    executablePath: process.env.CHROME_EXECUTABLE,
    args: ['--disable-background-networking'],
  })
})
after(async () => browser?.close())

test('健康工作台构建 · 认证故障、诊断重试、恢复、配置、键盘返回与会话失效', async t => {
  const context = await browser.newContext({ offline: true, locale: 'zh-CN', reducedMotion: 'reduce', viewport: { width: 390, height: 844 } })
  t.after(() => context.close())
  const page = await context.newPage()
  page.setDefaultTimeout(4000)
  const errors = []
  page.on('pageerror', e => errors.push(e.name))
  const origin = 'http://127.0.0.1:18319'
  const entry = '/v0/resource/plugins/freetier/console/'
  const diagnostic = { upstream_status: 401, upstream_code: '4011', action: 'reauthenticate', summary: '上游拒绝了认证。', raw: 'private-response' }
  const item = { vendor_id: 'fixture', account_id: 'a'.repeat(64), status: 'manual_required', manual_reason: 'reauthenticate',
    last_self_check: { at: '2025-01-01T00:00:00Z', quota: 'ok', result: 'passed', host_cooldown_reset: 'cleared' },
    last_error: diagnostic, models: [{ model_id: 'long'.repeat(80), status: 'manual_required', manual_reason: 'quota_exhausted',
      last_error: { ...diagnostic, upstream_status: 400, upstream_code: '1005', action: 'quota_exhausted', summary: '额度不足。' } }] }
  const snapshot = { schema_version: 1, accounts: [item,
    { vendor_id: 'fixture', account_id: 'b'.repeat(64), status: 'healthy', models: [] },
    { vendor_id: 'fixture', account_id: 'c'.repeat(64), status: 'cooling_down', cooldown_stage: 1, models: [] }],
    aliases: [{ alias: 'example', channels: 2, available_channels: 0, checking_channels: 0, unknown_channels: 0 }] }
  snapshot.accounts.splice(1, 0, { vendor_id: 'disabled', account_id: 'd'.repeat(64), status: 'disabled', models: [] })
  let delivery = 0, history = 0, expired = false
  const settings = { max_minutes: 360, webhook_configured: true, smtp_configured: false, alerts: true, recovery: false }
  await page.route('**/*', async route => {
    const req = route.request()
    const url = new URL(req.url())
    if (url.origin !== origin) return route.abort()
    if (url.pathname === entry) {
      const kind = url.searchParams.get('workspace')
      const file = kind === 'health' ? 'index.html' : 'connect.' + kind
      const contentType = { health: 'text/html', js: 'text/javascript', css: 'text/css' }[kind]
      const body = (await readFile(new URL('../../internal/admin/memberweb/' + file, import.meta.url), 'utf8'))
        .replaceAll('./connect.', '?workspace=')
      return route.fulfill({ contentType, body })
    }
    if (expired) return route.fulfill({ status: 401 })
    if (url.pathname.endsWith('/health')) return route.fulfill({ json: snapshot })
    if (url.pathname.endsWith('/settings')) {
      if (req.method() === 'POST') Object.assign(settings, req.postDataJSON())
      return route.fulfill({ json: settings })
    }
    if (url.pathname.endsWith('/test')) return route.fulfill({ status: delivery++ ? 200 : 502, json: {} })
    if (url.pathname.endsWith('/upstream-errors')) return route.fulfill({ status: history++ ? 200 : 503, json: { records: [] } })
    return route.abort()
  })
  await page.goto(origin + entry + '?workspace=health')
  await page.locator('#admin-key').fill('fixture')
  await page.keyboard.press('Enter')
  const button = name => page.getByRole('button', { name })
  await page.getByText(/需重新登录/).first().waitFor()
  assert.equal(await page.locator('.ring circle').getAttribute('stroke-dasharray'), '120 360')
  await button(/详情/).first().click()
  await button(/诊断暂不可用/).click()
  await page.getByText('暂无错误记录').waitFor()
  assert.doesNotMatch(await page.locator('body').innerText(), /private-response|宿主尚未确认恢复/)
  assert.equal(await page.getByText('通过', { exact: true }).count(), 0)
  assert.equal(await page.locator('main a').first().getAttribute('href'), entry.slice(0, -1) + '#health-' + item.account_id.slice(0, 12))
  item.last_self_check.host_cooldown_reset = 'unavailable'
  const previousHistory = history
  await button(/刷新/).click()
  await page.getByText(/宿主尚未确认恢复/).waitFor()
  await page.getByText('暂无错误记录').waitFor()
  assert.ok(history > previousHistory)
  assert.equal(await page.locator('.model-issue').count(), 1)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  if (process.env.HEALTH_EVIDENCE) await page.screenshot({ path: process.env.HEALTH_EVIDENCE + '/narrow.png', fullPage: true })
  await page.getByLabel('替换 Webhook').check()
  await page.locator('[name=url]').fill('http://example.invalid')
  await button(/保存设置/).click()
  await page.getByText(/请输入不含用户名/).waitFor()
  assert.equal(await page.locator('.setting-fields').evaluate(el => getComputedStyle(el).display), 'grid')
  await page.locator('[name=url]').fill('  https://example.invalid/hook  ')
  await page.keyboard.press('Escape')
  await page.getByLabel('配置 SMTP').check()
  for (const [name, value] of Object.entries({ host: ' mail.example.invalid ', username: ' user ', password: ' fixture ', from: 'a@example.test', to: 'b@example.test' })) {
    await page.locator('[name=' + name + ']').fill(value)
  }
  await button(/保存设置/).click()
  await page.getByText('设置已保存').waitFor()
  assert.equal(settings.webhook.url, 'https://example.invalid/hook')
  assert.equal(settings.smtp.host, 'mail.example.invalid')
  assert.equal(settings.smtp.username, 'user')
  assert.equal(settings.smtp.password, ' fixture ')
  await button(/测试发送 Webhook/).click()
  await button(/重试 Webhook/).click()
  await page.getByText('测试已发送').waitFor()
  await page.locator('[name=minutes]').fill('30')
  await page.getByLabel('恢复时通知').check()
  await button(/保存设置/).click()
  await page.getByText('设置已保存').waitFor()
  assert.equal(settings.max_minutes, 30)
  assert.ok(settings.recovery)
  await page.getByLabel('启用全局异常告警').uncheck()
  await button(/保存设置/).click()
  await page.getByLabel('启用全局异常告警').check()
  assert.ok(!await page.getByLabel('恢复时通知').isChecked())
  item.status = 'checking'
  item.check_phase = 'confirming'
  await button(/刷新/).click()
  await page.getByText('等待宿主确认恢复').waitFor()
  assert.match(await page.locator('body').innerText(), /需重新登录/)
  item.models = [{ model_id: 'disabled', status: 'disabled' }]
  item.status = 'healthy'
  item.manual_reason = ''
  item.last_error = null
  item.check_phase = ''
  item.last_self_check = { quota: 'ok', result: 'passed', at: '2026-01-01T12:00:00Z' }
  await button(/刷新/).click()
  await page.getByText('2/3').waitFor()
  await button(/← 运营概览/).click()
  assert.equal(await page.evaluate(() => document.activeElement.id), 'doctor')
  await page.setViewportSize({ width: 1440, height: 960 })
  await button(/账号池/).click()
  assert.doesNotMatch(await page.locator('body').innerText(), /需重新登录/)
  assert.equal(await page.locator('.ring circle').getAttribute('stroke-dasharray'), '240 360')
  snapshot.accounts.at(-1).last_error = { ...diagnostic, action: 'check_request', category: 'image_invalid',
    upstream_status: 400, upstream_code: null, summary: '上游拒绝了图片参数，请检查图片格式和大小后再试。' }
  await button(/刷新/).click()
  await button(/English/).click()
  await button(/Details/).last().click()
  await page.getByText(/Automatic recovery/).waitFor()
  await page.getByText(/Next probe —/).waitFor()
  await page.getByText('Image rejected. Check the image format and size.').waitFor()
  if (process.env.HEALTH_EVIDENCE) await page.screenshot({ path: process.env.HEALTH_EVIDENCE + '/desktop.png', fullPage: true })
  await page.keyboard.press('Escape')
  await page.getByRole('heading', { name: 'Accounts', exact: true }).waitFor()
  snapshot.accounts = []
  snapshot.aliases = []
  await button(/Refresh/).click()
  await page.getByText('No accounts', { exact: true }).waitFor()
  assert.equal(await page.locator('.ring circle').getAttribute('stroke-dasharray'), '0 360')
  await button(/View health/).click()
  await page.getByRole('heading', { name: 'Automation & notifications' }).waitFor()
  await page.locator('main a').first().evaluate(a => {
    a.addEventListener('click', e => e.preventDefault(), { once: true })
    a.click()
  })
  await Promise.all([page.waitForResponse(r => r.url().endsWith('/health')), button(/Refresh/).click()])
  snapshot.accounts = [item]
  await button(/Refresh/).click()
  await page.getByRole('heading', { name: /fixture · aaaa/ }).waitFor()
  expired = true
  await button(/Refresh/).click()
  await page.locator('#admin-key').waitFor()
  assert.deepEqual(errors, [])
})
