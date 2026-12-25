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

const origin = 'http://127.0.0.1:18319'
const entry = '/v0/resource/plugins/freetier/connect'
const baseURL = origin + '/v1'
const key = 'qh-member-' + 'a'.repeat(64)
const model = 'demo-model'
const catalogModel = {
  id: model, sources: ['fixture'], context_length: 1024, images: false, tools: false, min_rate: null, max_rate: null,
}
const profile = { display_name: 'Fixture', base_url: baseURL, models: [catalogModel] }
const preview = {
  id: 'opencode', model, base_url: baseURL, filename: 'opencode.json', instructions: 'Demo config',
  content: '{"model":"demo-model"}',
}
const guide = {
  id: 'api', model, base_url: baseURL, filename: 'request.sh', instructions: 'Demo request',
  content: 'curl -H "Authorization: Bearer $QUOTA_HUB_KEY" ' + baseURL + '/chat/completions',
}
const assets = new Map([
  [entry, ['index.html', 'text/html']],
  [entry + '.css', ['connect.css', 'text/css']],
  [entry + '.js', ['connect.js', 'text/javascript']],
])
const unavailable = { status: 503, json: { code: 'load_failed' } }

async function openConnection(t, replies = {}) {
  const context = await browser.newContext({ offline: true, locale: 'en-US' })
  t.after(() => context.close())
  const page = await context.newPage()
  page.setDefaultTimeout(5000)
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', {
      value: { writeText: async text => { window.copied = text } },
    })
  })
  const calls = []
  await page.route('**/*', async route => {
    const url = new URL(route.request().url())
    if (url.origin !== origin) return route.abort()
    const asset = assets.get(url.pathname)
    if (asset) {
      const [file, contentType] = asset
      const body = await readFile(new URL('../../internal/admin/memberweb/' + file, import.meta.url))
      return route.fulfill({ body, contentType })
    }
    const action = url.pathname.split('/').at(-1)
    calls.push(action)
    if (replies[action]) return route.fulfill(await replies[action](url))
    const data = {
      login: { token: 'qh-session-' + 'b'.repeat(64), expires_in: 900 },
      me: profile,
      export: preview, verify: guide, logout: {},
    }
    assert.ok(Object.hasOwn(data, action), `意外请求 ${action}`)
    return route.fulfill({ json: data[action] })
  })
  await page.goto(origin + entry)
  await page.locator('input[type=password]').fill(key)
  await page.getByRole('button', { name: 'Sign in', exact: true }).click()
  await page.getByRole('button', { name: /Get started/ }).waitFor()
  assert.equal(await page.locator('aside nav button').count(), 3)
  assert.equal(await page.getByRole('button', { name: /Accounts|Overview/ }).count(), 0)
  await page.getByRole('button', { name: /Get started/ }).click()
  return { page, calls, config: page.locator('.preview'), verification: page.locator('.verify') }
}

async function checkConfigActions(page, config) {
  await config.getByRole('heading', { name: preview.filename }).waitFor()
  assert.equal(await config.locator('pre').textContent(), preview.content)
  await config.getByRole('button', { name: 'Copy all' }).click()
  await page.getByText('Copied', { exact: true }).waitFor()
  assert.equal(await page.evaluate(() => window.copied), preview.content)
  const downloading = page.waitForEvent('download')
  await config.getByRole('button', { name: 'Download', exact: true }).click()
  const file = await downloading
  assert.equal(file.suggestedFilename(), preview.filename)
  assert.equal(await readFile(await file.path(), 'utf8'), preview.content)
}

test('指引返回 503 时配置仍可预览、复制和下载，指引可单独重试', async t => {
  let fail = true
  const { page, calls, config, verification } = await openConnection(t, {
    verify: () => fail ? unavailable : { json: guide },
  })
  await verification.getByRole('alert').waitFor()
  await checkConfigActions(page, config)
  assert.equal(calls.filter(action => action === 'verify').length, 1)
  const exportsBeforeRetry = calls.filter(action => action === 'export').length
  fail = false
  await verification.getByRole('button', { name: 'Retry', exact: true }).click()
  await verification.getByRole('button', { name: 'Copy command' }).waitFor()
  assert.equal(calls.filter(action => action === 'export').length, exportsBeforeRetry)
  fail = true
  await verification.getByRole('button', { name: 'Copy command' }).click()
  await verification.getByRole('alert').waitFor()
  await checkConfigActions(page, config)
})

test('指引延迟返回期间配置可预览、复制和下载', async t => {
  const result = Promise.withResolvers()
  t.after(() => result.resolve({ json: guide }))
  const { page, config, verification } = await openConnection(t, { verify: () => result.promise })
  await checkConfigActions(page, config)
  await verification.getByText('Loading…', { exact: true }).waitFor()
  result.resolve({ json: guide })
  await verification.getByRole('button', { name: 'Copy command' }).waitFor()
})

test('配置可单独重试，指引重新鉴权失败会统一清理两个面板', async t => {
  let fail = true
  let disabled = false
  const { page, calls, config, verification } = await openConnection(t, {
    export: () => fail ? unavailable : { json: preview },
    verify: () => disabled ? { status: 403, json: { code: 'disabled' } } : { json: guide },
  })
  await config.getByRole('alert').waitFor()
  await verification.getByRole('button', { name: 'Copy command' }).waitFor()
  fail = false
  await config.getByRole('button', { name: 'Retry', exact: true }).click()
  await config.getByRole('heading', { name: preview.filename }).waitFor()
  assert.equal(calls.filter(action => action === 'verify').length, 1)
  disabled = true
  await verification.getByRole('button', { name: 'Copy command' }).click()
  await page.getByText('Member access is disabled.', { exact: false }).waitFor()
  assert.equal(await config.count(), 0)
  assert.equal(await verification.count(), 0)
})

for (const [failed, nextModel] of [['export', 'replacement-model'], ['verify', 'replacement-model'], ['export', model]]) {
  test(`${failed} 模型不可用时刷新目录并恢复 ${nextModel} 的预览和指引`, async t => {
    const refreshing = Promise.withResolvers()
    const catalog = Promise.withResolvers()
    const updated = { ...profile, models: [{ ...catalogModel, id: nextModel }] }
    const nextPreview = { ...preview, model: nextModel, content: JSON.stringify({ model: nextModel }) }
    const nextGuide = { ...guide, model: nextModel, content: guide.content + ' --data ' + nextModel }
    let catalogReads = 0
    let refreshed = false
    t.after(() => catalog.resolve({ json: updated }))

    const modelsRequested = { export: [], verify: [] }
    const respond = (panel, url, initial, replacement) => {
      const requested = url.searchParams.get('model')
      modelsRequested[panel].push(requested)
      if (!refreshed && panel === failed) return { status: 403, json: { code: 'model_unavailable' } }
      return { json: requested === nextModel && refreshed ? replacement : initial }
    }
    const { page, config, verification } = await openConnection(t, {
      me: () => {
        if (++catalogReads === 1) return { json: profile }
        refreshing.resolve()
        return catalog.promise
      },
      export: url => respond('export', url, preview, nextPreview),
      verify: url => respond('verify', url, guide, nextGuide),
    })
    const failedPanel = failed === 'export' ? config : verification
    const readyPanel = failed === 'export' ? verification : config
    const readyContent = failed === 'export' ? guide.content : preview.content
    const refresh = failedPanel.getByRole('button', { name: 'Refresh models', exact: true })

    await readyPanel.getByText(readyContent, { exact: true }).waitFor()
    await refresh.click()
    await refreshing.promise
    assert.equal(await refresh.isDisabled(), true)
    assert.equal(await readyPanel.getByText(readyContent, { exact: true }).isVisible(), true)
    assert.deepEqual(modelsRequested, { export: [model], verify: [model] })

    refreshed = true
    catalog.resolve({ json: updated })
    await config.getByText(nextPreview.content, { exact: true }).waitFor()
    await verification.getByText(nextModel === model ? guide.content : nextGuide.content, { exact: true }).waitFor()
    assert.equal(await page.locator('#model').inputValue(), nextModel)
    assert.deepEqual(modelsRequested, {
      export: [model, nextModel],
      verify: nextModel === model ? [model] : [model, nextModel],
    })
  })
}

test('Cherry Studio 成员配置字段保持单列，不套用通知表单网格', async t => {
  const { page } = await openConnection(t, {
    export: url => ({ json: url.searchParams.get('client') === 'cherry-studio'
      ? { ...preview, id: 'cherry-studio', fields: ['URL', 'Model'].map(label => ({ label, value: model, copyable: true })) }
      : preview }),
  })
  await page.getByRole('button', { name: 'Cherry Studio' }).click()
  const rows = page.locator('.preview .fields > .row')
  await rows.last().waitFor()
  assert.equal(await rows.count(), 2)
  assert.equal(await page.locator('.preview .fields').evaluate(el => getComputedStyle(el).display), 'block')
  assert.ok((await rows.last().boundingBox()).y > (await rows.first().boundingBox()).y)
})
