import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { clients, failure } from './api.ts'
import type { Client, Failure, Model, Profile, Selection, Session, Snippet, Verification } from './api.ts'
import type { Language, Message, Translate } from './i18n.ts'
import { clientName, rate } from './models.ts'

interface ConnectionProps {
  session: Session
  profile: Profile
  selection: Selection
  verified?: Verification
  language: Language
  t: Translate
  change: (value: Selection) => void
  refresh: () => void
  onVerified: (value?: Verification) => void
}

function ClientPicker({ client, t, choose }: { client: Client; t: Translate; choose: (id: Client) => void }) {
  return <>
    <h2 id="clients">1　{t('clientStep')}</h2>
    <div role="group" className="options" aria-labelledby="clients">
      {clients.map(id => <button key={id} aria-pressed={id === client} onClick={() => choose(id)}>{clientName(id, t)}</button>)}
    </div>
  </>
}

function ModelPicker({ model, models, t, choose }: {
  model: string; models: Model[]; t: Translate; choose: (id: string) => void
}) {
  return <>
    <h2><label htmlFor="model">2　{t('modelStep')}</label></h2>
    <select id="model" value={model} onChange={event => choose(event.target.value)}>
      {models.map(item => <option key={item.id} value={item.id}>{item.id}　{rate(item, t).label}</option>)}
    </select>
  </>
}

type ExportAction = 'download' | 'copy' | 'address' | number

function ConfigPreview({ snippet, t, error, retry, busy, perform }: {
  snippet?: Snippet; t: Translate; error?: Failure; retry: () => void; busy: boolean
  perform: (action: ExportAction) => void
}) {
  if (error) return <section className="panel preview row">
    <p role="alert" className="warning">{t(error)}</p>
    <button onClick={retry}>{t(error === 'model_unavailable' ? 'refresh' : 'retry')}</button>
  </section>
  if (!snippet) return <section className="panel preview muted" role="status">{t('loading')}</section>
  return <section className="panel preview">
    <div className="row">
      <h2 id="preview-title">{snippet.filename}</h2>
      <div className="inline">
        <button disabled={busy} onClick={() => perform('copy')}>{t('copyAll')}</button>
        <button disabled={busy} onClick={() => perform('download')}>{t('download')}</button>
      </div>
    </div>
    <p className="muted">{snippet.instructions}</p>
    {snippet.fields ? <div className="fields" role="group" aria-labelledby="preview-title">
      {snippet.fields.map((field, i) => <div key={i} className="row">
        <div><span className="muted">{field.label}</span><code>{field.value}</code></div>
        {field.copyable && <button disabled={busy} aria-label={t('copy') + ' · ' + field.label + ' · ' + field.value}
          onClick={() => perform(i)}>{t('copy')}</button>}
      </div>)}
    </div> : <pre tabIndex={0} aria-labelledby="preview-title">{snippet.content}</pre>}
    <p className="muted">{t('noSecret')}</p>
  </section>
}

function VerifyStatus({ t, verified, error, verify, refresh, verifying, disabled }: {
  t: Translate; verified?: Verification; error?: Failure; verify: () => void; refresh: () => void
  verifying: boolean; disabled: boolean
}) {
  return <section className="panel stack verify">
    <h2>3　{t('verifyStep')}</h2>
    <div className="check">
      <p className="muted">{t('verifyNote')}</p>
      <div role="status" aria-live="polite">
        {verified && <p className="success">✓ {t('connected')} · {verified.latency_ms} ms</p>}
        {error && <p className="warning">{t(error)}</p>}
      </div>
      {error === 'model_unavailable' ? <div className="row">
        <button onClick={() => document.getElementById('model')?.focus()}>{t('changeModel')}</button>
        <button onClick={refresh}>{t('refresh')}</button>
      </div> : <button className="primary" disabled={disabled || error === 'quota_exhausted' || error === 'manual_verification'} onClick={verify}>
        {t(verifying ? 'verifying' : error ? 'retryVerify' : 'verify')}
      </button>}
      <small>{t('verifyScope')}</small>
    </div>
  </section>
}

export function Connection(props: ConnectionProps) {
  const { t, language, session, profile, selection, verified, change, refresh, onVerified } = props
  const { client, model } = selection
  const [snippet, setSnippet] = useState<Snippet>()
  const [previewError, setPreviewError] = useState<Failure>()
  const [verifyError, setVerifyError] = useState<Failure>()
  const [busy, setBusy] = useState<'verify' | 'export'>()
  const [notice, setNotice] = useState<Message>()
  const [manual, setManual] = useState('')
  const [attempt, setAttempt] = useState(0)
  const fallback = useRef<HTMLTextAreaElement>(null)
  const current = useRef<AbortController | null>(null)
  const download = useRef<string | null>(null)
  const ids = JSON.stringify(profile.models.map(item => item.id))

  useLayoutEffect(() => {
    const controller = new AbortController()
    current.current = controller
    setSnippet(undefined)
    setBusy(undefined)
    setVerifyError(undefined)
    setPreviewError(undefined)
    setNotice(undefined)
    setManual('')
    session.preview({ client, model }, language, controller.signal).then(data => {
      if (!controller.signal.aborted) setSnippet(data)
    }, error => {
      if (!controller.signal.aborted) setPreviewError(failure(error))
    })
    return () => {
      controller.abort()
      if (download.current) URL.revokeObjectURL(download.current)
      download.current = null
    }
  }, [session, client, model, language, ids, attempt])

  useEffect(() => {
    if (!notice) return
    const timer = window.setTimeout(() => setNotice(undefined), 2600)
    return () => window.clearTimeout(timer)
  }, [notice])

  useEffect(() => {
    if (!manual) return
    fallback.current?.select()
    fallback.current?.scrollIntoView({ block: 'nearest' })
  }, [manual])

  async function perform(action: ExportAction) {
    const signal = current.current?.signal
    if (!signal || !snippet || busy) return
    setManual('')
    setNotice(undefined)
    setBusy('export')
    try {
      // 使用前重新鉴权。若模型集合改变，先更新可见预览，不复制用户尚未核对的内容。
      const fresh = await session.preview(selection, language, signal)
      if (signal.aborted) return
      if (fresh.content !== snippet.content) {
        setSnippet(fresh)
        setNotice('newPreview')
        onVerified(undefined)
        return
      }
      if (action === 'download') {
        const file = URL.createObjectURL(new Blob([fresh.content], { type: 'text/plain;charset=utf-8' }))
        download.current = file
        const link = document.createElement('a')
        link.href = file
        link.download = fresh.filename
        link.click()
        window.setTimeout(() => {
          URL.revokeObjectURL(file)
          if (download.current === file) download.current = null
        }, 0)
        setNotice('requested')
        return
      }
      const value = typeof action === 'number' ? fresh.fields?.[action]?.value
        : action === 'address' ? fresh.base_url : fresh.content
      if (!value) return
      try {
        await navigator.clipboard.writeText(value)
        if (!signal.aborted) setNotice('copied')
      } catch {
        if (!signal.aborted) setManual(value)
      }
    } catch (error) {
      if (!signal.aborted) {
        setSnippet(undefined)
        setPreviewError(failure(error))
        onVerified(undefined)
      }
    } finally {
      if (!signal.aborted) setBusy(undefined)
    }
  }

  async function verify() {
    const signal = current.current?.signal
    if (!signal || !snippet || busy) return
    setBusy('verify')
    setVerifyError(undefined)
    setNotice(undefined)
    setManual('')
    onVerified(undefined)
    try {
      const result = await session.verify(selection, signal)
      if (!signal.aborted) onVerified(result)
    } catch (error) {
      if (signal.aborted) return
      const reason = failure(error)
      setVerifyError(reason)
      if (reason === 'model_unavailable') {
        setSnippet(undefined)
        setPreviewError(reason)
      }
    } finally {
      if (!signal.aborted) setBusy(undefined)
    }
  }

  return <div className="connection">
    <section className="stack panel choices">
      <ClientPicker client={client} t={t} choose={id => change({ client: id, model })} />
      <ModelPicker model={model} t={t} models={profile.models} choose={id => change({ client, model: id })} />
      <p className="muted">{client === 'api' ? t('onlySelected') : t('allModels').replace('{n}', String(profile.models.length))}</p>
      <div className="stack info">
        <div className="row"><span className="muted">{t('credential')}</span>
          <span className="success">✓ {t('active')}</span></div>
        <div className="row"><code aria-label={t('base')}>{profile.base_url}</code>
          <button className="link" disabled={!!busy || !snippet} onClick={() => perform('address')}>{t('copyAddress')}</button></div>
      </div>
    </section>
    <ConfigPreview key={snippet?.content} snippet={snippet} t={t} error={previewError}
      busy={!!busy} perform={perform} retry={() => previewError === 'model_unavailable' ? refresh() : setAttempt(v => v + 1)} />
    {manual && <label className="stack panel manual">
      <span role="status">{t('manual')}</span>
      <textarea value={manual} ref={fallback} readOnly onFocus={event => event.target.select()} />
    </label>}
    <VerifyStatus t={t} verified={verified} error={verifyError} verify={verify} refresh={refresh}
      verifying={busy === 'verify'} disabled={!!busy || !snippet} />
    {notice && <div className="toast" role="status">{t(notice)}</div>}
  </div>
}
