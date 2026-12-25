import { useCallback, useEffect, useRef, useState } from 'react'
import { AppShell, LanguageButton, Logo } from './AppShell.tsx'
import type { LocaleProps, Page } from './AppShell.tsx'
import { checks, counts, currentCheck, management, outage } from './health.ts'
import type { Account, Client, Diagnostic, History, Snapshot, Status } from './health.ts'
import { Automation } from './Automation.tsx'

const labels: Record<string, [string, string]> = {
  healthy: ['正常', 'Healthy'], manual_required: ['待人工恢复', 'Manual recovery'],
  cooling_down: ['冷却中', 'Cooling down'], half_open: ['半开探活', 'Half-open probe'],
  checking: ['自检中', 'Checking'], disabled: ['已停用', 'Disabled'],
  error: ['宿主异常', 'Host error'], unavailable: ['宿主不可用', 'Host unavailable'],
  reauthenticate: ['需重新登录', 'Sign-in required'], invalid_credential: ['授权无效，请重新登录', 'Invalid credentials. Sign in again.'],
  quota_exhausted: ['额度耗尽，请检查余额或切换模型', 'Quota exhausted. Check balance or switch models.'],
  model_unavailable: ['模型不可用，请检查权限或停用模型', 'Model unavailable. Check access or disable the model.'],
  no_probe_model: ['请先启用可探测的模型', 'Enable a model for the check.'],
  self_check_failed: ['自检失败，请检查授权与模型权限', 'Check failed. Review credentials and model access.'],
  self_check_interrupted: ['自检中断，请重新自检', 'Check interrupted. Run it again.'],
  wait_cooldown: ['等待自动恢复', 'Wait for automatic recovery.'],
  disable_model: ['检查模型权限，确认不可用后停用模型', 'Check access and disable the model if unavailable.'],
  check_request: ['检查模型权限与请求参数', 'Check model access and request parameters.'],
  retry_later: ['上游暂不可用，请稍后重试', 'Upstream unavailable. Retry later.'],
  passed: ['通过', 'Passed'], ok: ['通过', 'Passed'], failed: ['失败', 'Failed'],
  unsupported: ['不支持', 'Unsupported'], not_checked: ['未执行', 'Not run'],
  exhausted: ['已耗尽', 'Exhausted'], waiting: ['等待中', 'Queued'],
}
function label(key: string, en: boolean) {
  return Object.hasOwn(labels, key) ? labels[key]![en ? 1 : 0] : en ? 'Unknown' : '未知'
}
function accountName(row: Account) { return row.vendor_id + ' · ' + row.account_id.slice(0, 12) }
function date(value: string, en: boolean) { return new Date(value).toLocaleString(en ? 'en' : 'zh-CN') }

function Badge({ row, en }: { row: Status; en: boolean }) {
  return <b className={row.status === 'healthy' ? 'success' : 'warning'}>
    {label(row.status, en)}{row.manual_reason === 'reauthenticate' && ' · ' + label('reauthenticate', en)}
  </b>
}

function diagnosisText(item: Diagnostic, en: boolean) {
  // 中文安全摘要已包含建议。英文按同一错误类别区分具体原因。
  if (!en && item.summary) return item.summary
  if (item.upstream_code === '1005') return en ? 'Model quota exhausted. Check the balance or switch models.' : label('quota_exhausted', false)
  if (item.upstream_code === 'InferHub.4004.200' || (item.upstream_code === '4004' && item.action === 'quota_exhausted')) {
    return en ? 'Free entitlement unavailable. Check eligibility or switch models.' : '免费权益不可用，请检查权益或切换模型。'
  }
  if (!en) return label(item.action, false)
  if (item.summary === '等待上游响应超时，请稍后重试。') return 'Upstream timed out. Retry later.'
  switch (item.category) {
    case 'prompt_too_long': return 'Context limit exceeded. Shorten the input and retry.'
    case 'content_blocked': return 'Content rejected. Review the input and retry.'
    case 'image_invalid': return 'Image rejected. Check the image format and size.'
    case 'account_fault': return 'Channel unavailable. Retry later or contact the administrator.'
  }
  switch (item.action) {
    case 'reauthenticate': return 'Upstream authentication failed. Check credentials and sign in again.'
    case 'wait_cooldown': return 'Upstream rate limit reached. Wait for automatic recovery.'
    case 'disable_model': return 'Model unavailable. Check quota and access before disabling it.'
    case 'check_request': return 'Request rejected. Check model access and request parameters.'
    default: return label(item.action, true)
  }
}

function Diagnosis({ item, en }: { item: Diagnostic; en: boolean }) {
  return <div className="diagnosis">
    <code>HTTP {item.upstream_status ?? '—'}　{en ? 'Code' : '业务码'} {item.upstream_code ?? '—'}</code>
    <p>{diagnosisText(item, en)}</p>
  </div>
}

function Details({ row, en }: { row: Status; en: boolean }) {
  const [quota, probe] = checks(row)
  const last = currentCheck(row)
  const cooling = ['cooling_down', 'half_open'].includes(row.status)
  return <div className="stack check">
    <Badge row={row} en={en} />
    {cooling && <p>{en ? 'Stage' : '冷却阶段'} {row.cooldown_stage} · {en ? 'Next probe' : '下次探活'} {row.next_probe_at ? date(row.next_probe_at, en) : '—'}
      <br />{en ? 'Automatic recovery on the next eligible request. No action needed.' : '到期后由下一次请求自动探活，无需手工干预。'}</p>}
    {row.manual_reason && row.manual_reason !== 'reauthenticate' && row.manual_reason !== row.last_error?.action && <p>{label(row.manual_reason, en)}</p>}
    {row.last_error && <Diagnosis item={row.last_error} en={en} />}
    {row.manual_reason === 'reauthenticate' && <p>{en
      ? 'Sign in again for this account. The alert stays until quota and connectivity pass and the host confirms recovery.'
      : '请为此账号重新登录。额度查询和最小连通自检都通过，且宿主确认恢复后，告警才会解除。'}</p>}
    <div className="row">
      <span>{en ? 'Quota check' : '额度查询'}　<b>{label(quota!, en)}</b></span>
      <span>{en ? 'Minimal connectivity' : '最小连通自检'}　<b>{label(probe!, en)}</b></span>
    </div>
    {row.status === 'manual_required' && row.manual_reason === 'reauthenticate' && quota === 'ok' && probe === 'passed' && last?.host_cooldown_reset === 'unavailable' &&
      <p className="warning">{en ? 'Host recovery was not confirmed. Check the saved credential and recheck.' : '宿主尚未确认恢复，请核对授权是否已保存并重新自检。'}</p>}
    {row.manual_reason === 'reauthenticate' && quota === 'unsupported' && <p className="warning">{en
      ? 'This provider cannot verify quota. The alert stays active. Use another channel.'
      : '该供应商不支持额度查询，无法完成双项验证，告警将保留。请切换其他渠道。'}</p>}
    {row.check_phase === 'confirming' && <p role="status">{en ? 'Awaiting host confirmation' : '等待宿主确认恢复'}</p>}
    <small>{en ? 'Last check' : '最近自检'}　{last ? date(last.at, en) : '—'}</small>
  </div>
}

function Diagnostics({ client, id, en }: { client: Client; id: string; en: boolean }) {
  const [history, setHistory] = useState<History>()
  const [failed, setFailed] = useState(false)
  const [attempt, retry] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    setFailed(false)
    client.request<History>('upstream-errors', undefined, controller.signal).then(data => {
      setHistory({ records: data.records.filter(r => r.channel_id === id).slice(0, 5) })
    }).catch(() => { if (!controller.signal.aborted) setFailed(true) })
    return () => controller.abort()
  }, [client, id, attempt])
  return <section className="panel stack">
    <h2>{en ? 'Recent upstream errors' : '最近上游错误'}</h2>
    {failed ? <button onClick={() => retry(attempt + 1)}>{en ? 'Diagnostics unavailable · Retry' : '诊断暂不可用 · 重试'}</button>
      : !history ? <small>…</small> : !history.records.length ? <small>{en ? 'No recent errors' : '暂无错误记录'}</small>
      : history.records.map(r => <div key={r.request_id}><small>{date(r.occurred_at, en)} · {r.request_id}</small><Diagnosis item={r} en={en} /></div>)}
  </section>
}

function HealthView({ client, initial, logout, ...locale }: LocaleProps & { client: Client; initial: Snapshot; logout: () => void }) {
  const { t, language } = locale
  const en = language === 'en'
  const [page, setPage] = useState<Page>('overview')
  const [focus, setFocus] = useState<string>()
  const [data, setData] = useState(initial)
  const [failed, setFailed] = useState(false)
  const [busy, setBusy] = useState(false)
  const [actionError, setActionError] = useState(false)
  const pending = useRef<AbortController | null>(null)
  const back = useRef<HTMLButtonElement>(null)
  const trigger = useRef<string>('')
  const actions = useRef(0)
  const [historyVersion, setHistoryVersion] = useState(0)
  const authorization = useRef<{ accounts: Account[]; expires: number } | null>(null)
  const refresh = useCallback(async () => {
    pending.current?.abort()
    const controller = new AbortController()
    pending.current = controller
    try {
      const result = await client.snapshot(controller.signal)
      if (controller.signal.aborted) return
      setData(result)
      setFailed(false)
      const before = authorization.current
      if (before && Date.now() >= before.expires) authorization.current = null
      else if (before) {
        const changed = result.accounts.filter(row => {
          const old = before.accounts.find(a => a.account_id === row.account_id)
          return !old || (row.status === 'checking' && old.status !== 'checking') ||
            old.last_self_check?.at !== row.last_self_check?.at
        })
        if (changed.length) authorization.current = null
        if (changed.length === 1) setFocus(changed[0]!.account_id)
      }
    } catch { if (!controller.signal.aborted) setFailed(true) }
    finally { if (pending.current === controller) pending.current = null }
  }, [client])
  const checking = data.accounts.some(a => a.status === 'checking')
  useEffect(() => {
    function visible() { if (!document.hidden && !pending.current) void refresh() }
    const timer = setInterval(visible, checking ? 2000 : 30000)
    document.addEventListener('visibilitychange', visible)
    window.addEventListener('focus', visible)
    return () => {
      clearInterval(timer)
      document.removeEventListener('visibilitychange', visible)
      window.removeEventListener('focus', visible)
    }
  }, [refresh, checking])
  useEffect(() => () => pending.current?.abort(), [])
  useEffect(() => {
    if (focus !== undefined) {
      back.current?.focus()
      window.scrollTo(0, 0)
    } else if (trigger.current) {
      const target = document.getElementById(trigger.current) ?? document.getElementById('doctor')
      target?.focus()
      trigger.current = ''
    }
  }, [focus])
  useEffect(() => {
    function escape(event: KeyboardEvent) {
      if (event.defaultPrevented || (event.target instanceof Element && event.target.closest('input, textarea, select'))) return
      if (event.key === 'Escape' && !document.querySelector('dialog[open]')) leaveDetail()
    }
    window.addEventListener('keydown', escape)
    return () => window.removeEventListener('keydown', escape)
  }, [])
  function leaveDetail() {
    authorization.current = null
    setFocus(undefined)
  }
  function open(id: string, source: string) {
    authorization.current = null
    actions.current++
    trigger.current = source
    setActionError(false)
    setFocus(id)
  }
  async function recheck(id: string, model?: string) {
    const action = ++actions.current
    setBusy(true)
    setActionError(false)
    try {
      await client.request('health/recheck', { account_id: id, model_id: model })
      await refresh()
    } catch { if (actions.current === action) setActionError(true) }
    finally { setBusy(false) }
  }

  const { accounts, aliases } = data
  const issues = accounts.filter(a => a.status !== 'disabled' && (a.status !== 'healthy' ||
    a.models.some(m => m.status !== 'healthy' && m.status !== 'disabled')))
  const { healthy, total, cooling, manual, angle } = counts(accounts)
  const selected = accounts.find(a => a.account_id === focus)
  const detail = focus !== undefined
  const list = page === 'overview' ? issues : accounts
  const legacy = location.pathname.replace(/\/+$/, '')
  const authorize = <a onClick={() => { authorization.current = { accounts, expires: Date.now() + 300000 } }}
    href={legacy + (selected ? '#health-' + selected.account_id.slice(0, 12) : '#btnAddAccount')} target="_blank" rel="noreferrer">{en ? 'Authorize or sign in again ↗' : '新授权或重新登录 ↗'}</a>
  const summary = <section className="panel row doctor">
    <div className="ring" role="img" aria-label={(en ? 'Healthy ' : '正常 ') + healthy + '/' + total}>
      <svg viewBox="0 0 100 100" aria-hidden="true"><circle cx="50" cy="50" r="44" pathLength="360" strokeDasharray={angle + ' 360'} /></svg>
      <b>{total ? healthy + '/' + total : '—'}</b><small>{en ? 'Available' : '可用账号'}</small>
    </div>
    <div className="stack check"><h2>Doctor · {en ? 'Channel health' : '渠道健康'}</h2>
      <div className="row"><span className="success">{tally('healthy', healthy)}</span>
        <span>{tally('cooling_down', cooling)}</span><span className="warning">{tally('manual_required', manual)}</span></div>
    </div>
    {!detail && <button className="primary" id="doctor" onClick={() => open(issues[0]?.account_id ?? accounts[0]?.account_id ?? '', 'doctor')}>
      {en ? 'View health' : '查看健康'} →</button>}
  </section>
  function tally(status: string, value: number) { return label(status, en) + ' ' + value }
  function retryButton(row: Status, model?: string) {
    if (!selected || row.status !== 'manual_required') return null
    return <button disabled={busy || selected.status === 'checking'} onClick={() => recheck(selected.account_id, model)}>
      {en ? 'Recheck after repair (uses quota)' : '修复后自检（消耗额度）'}</button>
  }

  return <AppShell {...locale} admin title={detail ? en ? 'Channel health' : '渠道健康' : undefined} name={en ? 'Administrator' : '管理员'} page={page}
    navigate={next => { authorization.current = null; trigger.current = ''; setFocus(undefined); setPage(next) }} logout={logout}
    action={<button onClick={() => { setHistoryVersion(v => v + 1); void refresh() }}>{en ? 'Refresh' : '刷新'}</button>}>
    {failed && <p role="alert" className="warning">{en ? 'Refresh failed. Showing the last snapshot.' : '刷新失败，当前显示上次快照。'}</p>}
    {page === 'market' ? <section className="panel stack">
      <a href={legacy + '#btnLoadModels'}>{en ? 'Manage models' : '管理模型'} →</a>
      {aliases.map(a => <p key={a.alias_id}>{a.alias}　{a.available_channels}/{a.channels}</p>)}
    </section> : page === 'connect' ? <section className="panel"><a href={legacy + '#clientExportLoad'}>{en ? 'Export client configuration' : '导出客户端配置'} →</a></section>
      : page === 'usage' ? <p className="panel">{t('noUsage')}</p> : <>
      {detail && <div className="row"><button ref={back} onClick={leaveDetail}>← {t(page)}</button>{authorize}</div>}
      {summary}
      {!accounts.length && <section className="panel row"><b>{en ? 'No accounts' : '暂无账号'}</b>{!detail && authorize}</section>}
      {aliases.filter(outage).map(a => <div className="panel warning" key={a.alias_id}>
        <b>{a.alias}</b> · {en ? 'All channels unavailable. Restore a channel or change the alias mapping.' : '全部渠道不可用。请恢复至少一个渠道或调整别名映射。'}
      </div>)}
      {detail ? <>
        {focus && !selected && <p role="alert">{en ? 'Account no longer present' : '该账号已不在列表中'}</p>}
        {selected && <section className="panel stack" aria-live="polite">
          <h2>{accountName(selected)}</h2>
          <Details row={selected} en={en} />
          {retryButton(selected)}
          {selected.models.map(m => <div className="stack model-issue" key={m.model_id}>
            <b>{m.model_id}</b><Details row={m} en={en} />{retryButton(m, m.model_id)}
          </div>)}
          {actionError && <p role="alert" className="warning">{en ? 'Could not confirm the check. Refresh before retrying.' : '未能确认自检，请刷新后再试。'}</p>}
        </section>}
        {selected && <Diagnostics client={client} id={selected.account_id} key={selected.account_id + ':' + historyVersion} en={en} />}
        <Automation client={client} en={en} />
      </> : accounts.length > 0 && <section className="panel stack">
        <div className="row"><h2>{page === 'accounts' ? t('accounts') : en ? 'Accounts to review' : '异常账号'} · {list.length}</h2>{authorize}</div>
        {!total && <small>{en ? 'No enabled accounts' : '暂无启用账号'}</small>}
        {total > 0 && !list.length && <p className="success">{en ? 'No issues' : '暂无异常'}</p>}
        {list.map(a => <div key={a.account_id} className="row account-line">
          <b>{accountName(a)}</b><Badge row={a} en={en} />
          {a.models.length > 0 && <small>{en ? 'Model records' : '模型记录'} · {a.models.length}</small>}
          {a.status === 'checking' && <small>{en ? 'Quota / connectivity' : '额度 / 连通'} · {checks(a).map(key => label(key, en)).join(' / ')}</small>}
          <button id={a.account_id} onClick={() => open(a.account_id, a.account_id)}>{en ? 'Details' : '详情'} →</button>
        </div>)}
      </section>}
    </>}
  </AppShell>
}

export function Admin(props: LocaleProps) {
  const en = props.language === 'en'
  const [session, setSession] = useState<{ client: Client; initial: Snapshot }>()
  const [error, setError] = useState(false)
  const [busy, setBusy] = useState(false)
  const current = useRef<Client | null>(null)
  const logout = useCallback(() => {
    current.current?.close()
    current.current = null
    setSession(undefined)
    setBusy(false)
  }, [])
  useEffect(() => {
    window.addEventListener('pagehide', logout)
    return () => window.removeEventListener('pagehide', logout)
  }, [logout])
  if (session) return <HealthView {...props} {...session} logout={logout} />
  return <div className="login">
    <header className="row"><Logo /><LanguageButton {...props} /></header>
    <main><form className="panel stack" onSubmit={async event => {
      event.preventDefault()
      if (busy) return
      const field = event.currentTarget.querySelector('input')!
      const client = management(field.value.trim(), () => { logout(); setError(true) })
      field.value = ''
      current.current = client
      setBusy(true)
      setError(false)
      try {
        const initial = await client.snapshot()
        if (current.current === client) setSession({ client, initial })
      } catch { if (current.current === client) { logout(); setError(true) } }
    }}>
      <h1>{en ? 'Operations' : '运营工作台'}</h1>
      <label htmlFor="admin-key">{en ? 'CPA management key' : 'CPA 管理密钥'}</label>
      <input id="admin-key" autoFocus required autoComplete="off" type="password" disabled={busy} />
      {error && <p className="warning" role="alert">{en ? 'Session expired or unavailable. Check the key and service.' : '会话失效或服务不可用，请检查管理密钥与服务。'}</p>}
      <button className="primary" disabled={busy}>{props.t(busy ? 'loggingIn' : 'login')}</button>
    </form></main>
  </div>
}
