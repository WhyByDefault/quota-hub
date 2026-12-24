import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import { clients, failure } from './api.ts'
import type { Client, Failure, Model, Profile, Selection, Session, Snippet } from './api.ts'
import type { Language, Message, Translate } from './i18n.ts'
import { clientName, rate } from './models.ts'

interface ConnectionProps {
  session: Session
  profile: Profile
  selection: Selection
  confirmed: boolean
  language: Language
  t: Translate
  change: (value: Selection) => void
  refresh: () => void
  onConfirmed: (value: boolean) => void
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

type ExportAction = 'download' | 'copy' | 'address' | 'copyGuide' | 'confirm' | number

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

const commonReturns = [
  ['401', 'invalid_key'], ['404', 'model_unavailable'], ['429', 'rate_limited'], ['connectionFailed', 'load_failed'],
] as const

function VerificationGuide({ t, guide, confirmed, busy, perform }: {
  t: Translate; guide: Snippet; confirmed: boolean; busy: boolean
  perform: (action: ExportAction) => void
}) {
  return <section className="panel stack verify">
    <h2>③　{t('verifyStep')}</h2>
    <p className="muted">{t('verifyNote')}</p>
    <div className="row">
      <h3 id="verification-command">{t('minimalRequest')}</h3>
      <button disabled={busy} onClick={() => perform('copyGuide')}>{t('copyCommand')}</button>
    </div>
    <p className="muted">{guide.instructions}</p>
    <pre tabIndex={0} aria-labelledby="verification-command">{guide.content}</pre>
    <h3 id="verification-response">{t('expectedReturn')}</h3>
    <pre tabIndex={0} aria-labelledby="verification-response">{'HTTP 200\n' + JSON.stringify({
      choices: [{ message: { role: 'assistant', content: t('exampleReply') } }],
    }, null, 2)}</pre>
    <h3>{t('commonReturns')}</h3>
    <dl className="return-list">
      {commonReturns.map(([status, hint]) => <div key={status}>
        <dt>{status === 'connectionFailed' ? t(status) : status}</dt><dd>{t(hint)}</dd>
      </div>)}
    </dl>
    <div role="status">
      {confirmed && <span className="success">✓ {t('confirmed')}</span>}
    </div>
    {!confirmed && <button className="confirm" disabled={busy} onClick={() => perform('confirm')}>{t('confirmConnection')}</button>}
  </section>
}

export function Connection(props: ConnectionProps) {
  const { t, language, session, profile, selection, confirmed, change, refresh, onConfirmed } = props
  const { client, model } = selection
  const [snippet, setSnippet] = useState<Snippet>()
  const [previewError, setPreviewError] = useState<Failure>()
  const [guide, setGuide] = useState<Snippet>()
  const [busy, setBusy] = useState(false)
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
    setBusy(false)
    setGuide(undefined)
    setPreviewError(undefined)
    setNotice(undefined)
    setManual('')
    Promise.all([session.preview({ client, model }, language, controller.signal),
      session.verificationGuide(model, language, controller.signal)]).then(([preview, command]) => {
      if (controller.signal.aborted) return
      setSnippet(preview)
      setGuide(command)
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
    setBusy(true)
    try {
      // 使用前重新鉴权。若模型集合改变，先更新可见预览，不复制用户尚未核对的内容。
      if ((action === 'copyGuide' || action === 'confirm') && guide) {
        const freshGuide = await session.verificationGuide(model, language, signal)
        if (signal.aborted) return
        if (freshGuide.content !== guide.content) {
          setGuide(freshGuide)
          setNotice('newPreview')
          onConfirmed(false)
          return
        }
        if (action === 'confirm') {
          onConfirmed(true)
          return
        }
        await copy(freshGuide.content, signal)
        return
      }
      const fresh = await session.preview(selection, language, signal)
      if (signal.aborted) return
      if (fresh.content !== snippet.content) {
        setSnippet(fresh)
        setNotice('newPreview')
        onConfirmed(false)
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
      await copy(value, signal)
    } catch (error) {
      if (!signal.aborted) {
        setSnippet(undefined)
        setGuide(undefined)
        setPreviewError(failure(error))
        onConfirmed(false)
      }
    } finally {
      if (!signal.aborted) setBusy(false)
    }
  }

  async function copy(value: string, signal: AbortSignal) {
    try {
      await navigator.clipboard.writeText(value)
      if (!signal.aborted) setNotice('copied')
    } catch {
      if (!signal.aborted) setManual(value)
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
    {snippet && guide && <VerificationGuide t={t} guide={guide} confirmed={confirmed} busy={busy} perform={perform} />}
    {notice && <div className="toast" role="status">{t(notice)}</div>}
  </div>
}
