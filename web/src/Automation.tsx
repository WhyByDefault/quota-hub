import { useEffect, useState } from 'react'
import { validWebhook } from './health.ts'
import type { Client, Settings } from './health.ts'

export function Automation({ client, en }: { client: Client; en: boolean }) {
  const [settings, setSettings] = useState<Settings>()
  const [attempt, retry] = useState(0)
  const [busy, setBusy] = useState(false)
  const [status, setStatus] = useState('')
  const [editHook, setEditHook] = useState(false)
  const [editMail, setEditMail] = useState(false)
  const [alerts, setAlerts] = useState(false)
  const [recovery, setRecovery] = useState(false)
  useEffect(() => {
    const ctrl = new AbortController()
    setStatus('')
    client.request<Settings>('health/settings', undefined, ctrl.signal).then(data => {
      setSettings(data)
      setAlerts(data.alerts)
      setRecovery(data.recovery && data.alerts)
    }).catch(() => { if (!ctrl.signal.aborted) setStatus('load') })
    return () => ctrl.abort()
  }, [client, attempt])

  async function save(form: HTMLFormElement) {
    const data = new FormData(form)
    const field = (name: string) => String(data.get(name) ?? '').trim()
    if (editHook && !validWebhook(field('url'))) { setStatus('url'); return }
    if (alerts && (recovery || !settings?.alerts) && !(editHook || editMail || settings?.webhook_configured || settings?.smtp_configured)) {
      setStatus('destination')
      return
    }
    setBusy(true)
    setStatus('')
    try {
      const updated = await client.request<Settings>('health/settings', {
        max_minutes: Number(field('minutes')), alerts, recovery: alerts && recovery,
        webhook: editHook ? { url: field('url'), chat_id: field('chat') } : undefined,
        smtp: editMail ? {
          host: field('host'), port: Number(field('port')), tls: field('tls'), username: field('username'),
          password: String(data.get('password') ?? ''), from: field('from'), to: field('to'),
        } : undefined,
      })
      setSettings(updated)
      setAlerts(updated.alerts)
      setRecovery(updated.recovery && updated.alerts)
      setEditHook(false)
      setEditMail(false)
      setStatus('saved')
    } catch { setStatus('invalid') }
    finally { setBusy(false) }
  }
  async function test(channel: string) {
    setBusy(true)
    setStatus('')
    try {
      await client.request('health/test', { channel })
      setStatus('sent')
    } catch { setStatus(channel) }
    finally { setBusy(false) }
  }
  const feedback: Record<string, string> = {
    saved: en ? 'Settings saved' : '设置已保存',
    sent: en ? 'Test sent' : '测试已发送',
    invalid: en ? 'Save failed. Check the destination and settings.' : '保存失败，请检查目标地址与配置。',
    url: en ? 'Enter an HTTPS URL without credentials.' : '请输入不含用户名和密码的 HTTPS 地址。',
    destination: en ? 'Configure a destination first.' : '请先配置通知通道。',
    webhook: en ? 'Webhook failed. Check the destination and retry.' : 'Webhook 测试失败，请检查目标并重试。',
    smtp: en ? 'SMTP failed. Check the mail settings and retry.' : 'SMTP 测试失败，请检查邮件设置并重试。',
  }
  return <section className="panel stack">
    <h2>{en ? 'Automation & notifications' : '自动化与通知'}</h2>
    {!settings ? status === 'load' ? <button onClick={() => retry(attempt + 1)}>{en ? 'Settings unavailable · Retry' : '设置加载失败 · 重试'}</button>
      : <p role="status">{en ? 'Loading…' : '加载中…'}</p>
      : <form autoComplete="off" onSubmit={event => { event.preventDefault(); void save(event.currentTarget) }}>
        <fieldset className="stack" disabled={busy}>
          <label className="row">{en ? 'Backoff cap in minutes (1–10080)' : '指数退避上限（1–10080 分钟）'}
            <input name="minutes" type="number" min="1" max="10080" required defaultValue={settings.max_minutes} /></label>
          <small>{en ? 'Stages at 5, 15 and 60 minutes, then the cap. Upstream retry delays take priority. Each outage alerts once.'
            : '按 5、15、60 分钟逐级退避，最后达到上限。上游要求更长等待时优先遵守。同一次故障只告警一次。'}</small>
          <label className="inline"><input type="checkbox" checked={alerts} onChange={e => setAlerts(e.target.checked)} />
            {en ? 'Enable shared alerts' : '启用全局异常告警'}</label>
          <label className="inline"><input type="checkbox" disabled={!alerts} checked={alerts && recovery} onChange={e => setRecovery(e.target.checked)} />
            {en ? 'Notify on recovery' : '恢复时通知'}</label>
          {!settings.webhook_configured && !settings.smtp_configured && <small className="warning">{en ? 'No destination configured. Alerts cannot be sent.' : '尚未配置通道，告警暂无法送达。'}</small>}
          <small>{en ? 'Tests use saved destinations. Replacing a channel replaces its credentials for all notifications.'
            : '测试只发送到已保存的目标。替换通道会同时替换所有通知使用的该通道凭证。'}</small>
          {(['webhook', 'smtp'] as const).map(channel => {
            const hook = channel === 'webhook'
            const name = hook ? 'Webhook' : 'SMTP'
            const configured = hook ? settings.webhook_configured : settings.smtp_configured
            const editing = hook ? editHook : editMail
            return <div key={channel} className="stack check">
              <div className="row">
                <label className="inline"><input type="checkbox" checked={editing}
                  onChange={e => (hook ? setEditHook : setEditMail)(e.target.checked)} />
                  {configured ? en ? 'Replace' : '替换' : en ? 'Configure' : '配置'} {name}</label>
                {configured && <button type="button" onClick={() => test(channel)}>
                  {status === channel ? en ? 'Retry' : '重试' : en ? 'Test' : '测试发送'} {name}</button>}
              </div>
              {editing && <div className="setting-fields">{hook ? <>
                <label>Webhook HTTPS<input required type="password" name="url" autoComplete="new-password" /></label>
                <label>Telegram Chat ID<input name="chat" /></label>
              </> : <>
                <label>{en ? 'SMTP host' : 'SMTP 主机'}<input name="host" required /></label>
                <label>{en ? 'Port' : '端口'}<input type="number" name="port" defaultValue="587" min="1" max="65535" required /></label>
                <label>TLS<select name="tls"><option value="starttls">STARTTLS</option><option value="ssl">TLS</option></select></label>
                <label>{en ? 'User' : '用户名'}<input name="username" /></label>
                <label>{en ? 'Password' : '密码'}<input name="password" type="password" autoComplete="new-password" /></label>
                <label>{en ? 'From' : '发件人'}<input name="from" type="email" required /></label>
                <label>{en ? 'To' : '收件人'}<input name="to" type="email" multiple required /></label>
              </>}</div>}
            </div>
          })}
          <div className="row">
            <button className="primary">{busy ? '…' : en ? 'Save settings' : '保存设置'}</button>
            <span role="status" className={['sent', 'saved'].includes(status) ? 'success' : 'warning'}>{feedback[status]}</span>
          </div>
        </fieldset>
      </form>}
  </section>
}
