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
  refreshModels: () => Promise<Profile | undefined>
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
    <button disabled={busy} onClick={retry}>{t(error === 'model_unavailable' ? 'refresh' : 'retry')}</button>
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

function VerificationGuide({ t, guide, error, retry, confirmed, busy, perform }: {
  t: Translate; guide?: Snippet; error?: Failure; retry: () => void; confirmed: boolean; busy: boolean
  perform: (action: ExportAction) => void
}) {
  return <section className="panel stack verify">
    <h2>③　{t('verifyStep')}</h2>
    <p className="muted">{t('verifyNote')}</p>
    {error ? <div className="row">
      <p role="alert" className="warning">{t(error)}</p>
      <button disabled={busy} onClick={retry}>{t(error === 'model_unavailable' ? 'refresh' : 'retry')}</button>
    </div> : !guide ? <p className="muted" role="status">{t('loading')}</p> : <>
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
    </>}
  </section>
}

export function Connection(props: ConnectionProps) {
  const { t, language, session, profile, selection, confirmed, change, refreshModels, onConfirmed } = props
  const { client, model } = selection
  const [snippet, setSnippet] = useState<Snippet>()
  const [previewError, setPreviewError] = useState<Failure>()
  const [guide, setGuide] = useState<Snippet>()
  const [guideError, setGuideError] = useState<Failure>()
  const [previewBusy, setPreviewBusy] = useState(false)
  const [guideBusy, setGuideBusy] = useState(false)
  const [notice, setNotice] = useState<Message>()
  const [manual, setManual] = useState('')
  const [previewAttempt, setPreviewAttempt] = useState(0)
  const [guideAttempt, setGuideAttempt] = useState(0)
  const fallback = useRef<HTMLTextAreaElement>(null)
  const previewRequest = useRef<AbortController | null>(null)
  const guideRequest = useRef<AbortController | null>(null)
  const download = useRef<string | null>(null)
  const ids = JSON.stringify(profile.models.map(item => item.id))

  useLayoutEffect(() => {
    const controller = new AbortController()
    previewRequest.current = controller
    setSnippet(undefined)
    setPreviewBusy(false)
    setPreviewError(undefined)
    session.preview({ client, model }, language, controller.signal).then(result => {
      if (!controller.signal.aborted) setSnippet(result)
    }, error => {
      if (!controller.signal.aborted) setPreviewError(failure(error))
    })
    return () => {
      controller.abort()
      if (download.current) URL.revokeObjectURL(download.current)
      download.current = null
    }
  }, [session, client, model, language, ids, previewAttempt])

  useLayoutEffect(() => {
    const controller = new AbortController()
    guideRequest.current = controller
    setGuide(undefined)
    setGuideBusy(false)
    setGuideError(undefined)
    session.verificationGuide(model, language, controller.signal).then(result => {
      if (!controller.signal.aborted) setGuide(result)
    }, error => {
      if (!controller.signal.aborted) setGuideError(failure(error))
    })
    return () => controller.abort()
  }, [session, client, model, language, ids, guideAttempt])

  useLayoutEffect(() => {
    setNotice(undefined)
    setManual('')
  }, [session, client, model, language, ids])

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

  async function retryPanel(forGuide: boolean) {
    const error = forGuide ? guideError : previewError
    const retry = forGuide ? setGuideAttempt : setPreviewAttempt
    if (error !== 'model_unavailable') {
      retry(v => v + 1)
      return
    }
    const signal = (forGuide ? guideRequest : previewRequest).current?.signal
    if (!signal || (forGuide ? guideBusy : previewBusy)) return
    const setBusy = forGuide ? setGuideBusy : setPreviewBusy
    setBusy(true)
    try {
      const updated = await refreshModels()
      // 目录变更会触发现有选择逻辑，目录未变时只重试报错面板。
      if (updated && !signal.aborted && JSON.stringify(updated.models.map(item => item.id)) === ids) {
        retry(v => v + 1)
      }
    } finally {
      if (!signal.aborted) setBusy(false)
    }
  }

  async function perform(action: ExportAction) {
    const forGuide = action === 'copyGuide' || action === 'confirm'
    const signal = (forGuide ? guideRequest : previewRequest).current?.signal
    const displayed = forGuide ? guide : snippet
    const setBusy = forGuide ? setGuideBusy : setPreviewBusy
    const setResult = forGuide ? setGuide : setSnippet
    const setError = forGuide ? setGuideError : setPreviewError
    if (!signal || !displayed || (forGuide ? guideBusy : previewBusy)) return
    setManual('')
    setNotice(undefined)
    setBusy(true)
    try {
      // 使用前重新鉴权。若模型集合改变，先更新可见预览，不复制用户尚未核对的内容。
      const fresh = await (forGuide ? session.verificationGuide(model, language, signal)
        : session.preview(selection, language, signal))
      if (signal.aborted) return
      if (fresh.content !== displayed.content) {
        setResult(fresh)
        setNotice('newPreview')
        onConfirmed(false)
        return
      }
      if (action === 'confirm') {
        onConfirmed(true)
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
        setResult(undefined)
        setError(failure(error))
        if (forGuide) onConfirmed(false)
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
          <button className="link" disabled={previewBusy || !snippet} onClick={() => perform('address')}>{t('copyAddress')}</button></div>
      </div>
    </section>
    <ConfigPreview key={snippet?.content} snippet={snippet} t={t} error={previewError}
      busy={previewBusy} perform={perform} retry={() => retryPanel(false)} />
    {manual && <label className="stack panel manual">
      <span role="status">{t('manual')}</span>
      <textarea value={manual} ref={fallback} readOnly onFocus={event => event.target.select()} />
    </label>}
    <VerificationGuide t={t} guide={guide} error={guideError} retry={() => retryPanel(true)}
      confirmed={confirmed} busy={guideBusy} perform={perform} />
    {notice && <div className="toast" role="status">{t(notice)}</div>}
  </div>
}
