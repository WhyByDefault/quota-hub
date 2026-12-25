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
  const entry = '/v0/resource/plugins/freetier/console'
  const diagnostic = { upstream_status: 401, upstream_code: '4011', action: 'reauthenticate', summary: '上游拒绝了认证。', raw: 'private-response' }
  const item = { vendor_id: 'fixture', account_id: 'a'.repeat(64), status: 'manual_required', manual_reason: 'reauthenticate',
    last_error: diagnostic, models: [{ model_id: 'long'.repeat(80), status: 'manual_required', manual_reason: 'quota_exhausted',
      last_error: { ...diagnostic, upstream_status: 400, upstream_code: '1005', action: 'quota_exhausted', summary: '额度不足。' } }] }
  const snapshot = { schema_version: 1, accounts: [item,
    { vendor_id: 'fixture', account_id: 'b'.repeat(64), status: 'healthy', models: [] },
    { vendor_id: 'fixture', account_id: 'c'.repeat(64), status: 'cooling_down', cooldown_stage: 1, models: [] }],
    aliases: [{ alias: 'example', channels: 2, available_channels: 0, checking_channels: 0, unknown_channels: 0 }] }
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
  assert.doesNotMatch(await page.locator('body').innerText(), /private-response/)
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth), 390)
  if (process.env.HEALTH_EVIDENCE) await page.screenshot({ path: process.env.HEALTH_EVIDENCE + '/narrow.png', fullPage: true })
  await page.getByLabel('替换 Webhook').check()
  await page.locator('[name=url]').fill('http://example.invalid')
  await button(/保存设置/).click()
  await page.getByText(/请输入不含用户名/).waitFor()
  await page.getByLabel('替换 Webhook').uncheck()
  await button(/测试发送 Webhook/).click()
  await button(/重试 Webhook/).click()
  await page.getByText('测试已发送').waitFor()
  await page.locator('[name=minutes]').fill('30')
  await page.getByLabel('恢复时通知').check()
  await button(/保存设置/).click()
  await page.getByText('设置已保存').waitFor()
  assert.equal(settings.max_minutes, 30)
  assert.ok(settings.recovery)
  item.status = 'checking'
  item.check_phase = 'confirming'
  await button(/刷新/).click()
  await page.getByText('等待宿主确认恢复').waitFor()
  assert.match(await page.locator('body').innerText(), /需重新登录/)
  item.status = 'healthy'
  item.manual_reason = ''
  item.last_error = null
  item.check_phase = ''
  item.last_self_check = { quota: 'ok', result: 'passed', at: '2026-01-01T12:00:00Z' }
  await button(/刷新/).click()
  await page.getByText('2/3').waitFor()
  await button(/← 运营概览/).click()
  assert.equal(await page.evaluate(() => document.activeElement.id), item.account_id)
  await page.setViewportSize({ width: 1440, height: 960 })
  await button(/账号池/).click()
  assert.doesNotMatch(await page.locator('body').innerText(), /需重新登录/)
  assert.equal(await page.locator('.ring circle').getAttribute('stroke-dasharray'), '240 360')
  await button(/English/).click()
  await button(/Details/).last().click()
  await page.getByText(/Automatic recovery/).waitFor()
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
  expired = true
  await button(/Refresh/).click()
  await page.locator('#admin-key').waitFor()
  assert.deepEqual(errors, [])
})
