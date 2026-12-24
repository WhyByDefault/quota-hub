import { useCallback, useEffect, useRef, useState } from 'react'
import { AppShell, LanguageButton, Logo } from './AppShell.tsx'
import type { LocaleProps, Page } from './AppShell.tsx'
import { Connection } from './Connection.tsx'
import { failure, signIn } from './api.ts'
import type { Failure, Model, Profile, Selection, Session } from './api.ts'
import { translate } from './i18n.ts'
import type { Language, Translate } from './i18n.ts'
import { clientName, contextSize, rate } from './models.ts'

function Login(props: LocaleProps & { error?: Failure; start: (key: string) => Promise<void> }) {
  const { t, error, start } = props
  const [busy, setBusy] = useState(false)
  const field = useRef<HTMLInputElement>(null)
  useEffect(() => { field.current?.focus() }, [error])
  return <div className="login">
    <header className="row"><Logo /><LanguageButton {...props} /></header>
    <main>
      <form className="stack panel" onSubmit={async event => {
        event.preventDefault()
        if (busy || !field.current) return
        const key = field.current.value.trim()
        field.current.value = ''
        setBusy(true)
        await start(key)
        setBusy(false)
        field.current?.focus()
      }}>
        <h1>{t('loginTitle')}</h1>
        <p className="muted">{t('loginIntro')}</p>
        <label htmlFor="member-key">{t('memberKey')}</label>
        <input ref={field} required type="password" id="member-key" placeholder={t('paste')} maxLength={128}
          disabled={busy} autoComplete="off" spellCheck="false" aria-describedby="member-help" />
        {error && <p role="alert" className="warning">{t(error)}</p>}
        <button className="primary" type="submit" disabled={busy}>{t(busy ? 'loggingIn' : 'login')}</button>
        <p className="muted" id="member-help">{t('memoryOnly')}</p>
      </form>
    </main>
  </div>
}

function ModelCard({ model, t, select }: { model: Model; t: Translate; select: () => void }) {
  const amount = rate(model, t)
  const mark = [...model.id].reduce((total, char) => total + char.charCodeAt(0), 0) % 4
  return <button className="model stack" onClick={select}>
    <span className="inline">
      <span aria-hidden="true" className={'mark mark-' + mark}>{['✳', '◎', '✦', '◈'][mark]}</span>
      <span className="model-title"><b>{model.id}</b><span className="muted">{model.sources.join(' · ')}</span></span>
    </span>
    <span className="row">
      <span>{t(model.images ? 'images' : 'chat')}{model.tools && ' · ' + t('tools')}</span>
      <span className="muted">{contextSize(model.context_length, t)}</span>
    </span>
    <span className="row"><b className={amount.tone}>{amount.label}</b><span>{t('select')} →</span></span>
  </button>
}

function useProfile(session: Session) {
  const [profile, setProfile] = useState<Profile>()
  const [error, setError] = useState<Failure>()
  const current = useRef<AbortController | null>(null)
  const refresh = useCallback((quiet = false) => {
    current.current?.abort()
    const controller = new AbortController()
    current.current = controller
    if (!quiet) setProfile(undefined)
    setError(undefined)
    return session.profile(controller.signal).then(data => {
      if (controller.signal.aborted) return
      setProfile(data)
      return data
    }, error => {
      if (!controller.signal.aborted) {
        setProfile(undefined)
        setError(failure(error))
      }
      return undefined
    })
  }, [session])
  useEffect(() => {
    refresh()
    const visible = () => { if (!document.hidden) refresh(true) }
    const timer = window.setInterval(visible, 60000)
    document.addEventListener('visibilitychange', visible)
    return () => {
      current.current?.abort()
      window.clearInterval(timer)
      document.removeEventListener('visibilitychange', visible)
    }
  }, [refresh])
  return { profile, error, refresh }
}

function Workspace(props: LocaleProps & { session: Session; logout: () => void }) {
  const { t, session, logout } = props
  const [page, setPage] = useState<Page>('overview')
  const [choice, setChoice] = useState<Selection>({ client: 'opencode', model: '' })
  const [confirmed, setConfirmed] = useState(false)
  const { profile, error, refresh } = useProfile(session)
  const models = profile?.models ?? []
  const selected = models.find(model => model.id === choice.model) ?? models[0]
  const selection: Selection = { client: choice.client, model: selected?.id ?? '' }
  const confirmedNow = confirmed && choice.model === selection.model

  useEffect(() => {
    if (error || (profile && !profile.models.some(model => model.id === choice.model))) {
      setConfirmed(false)
    }
  }, [profile, error, choice.model])

  function change(next: Selection) {
    if (next.client !== selection.client || next.model !== selection.model) setConfirmed(false)
    setChoice(next)
  }

  function openSetup(model: string) {
    change({ client: choice.client, model })
    setPage('connect')
  }

  const action = page === 'overview' && selected
    ? <button className="primary" onClick={() => openSetup(selected.id)}>{t(confirmedNow ? 'edit' : 'first')} →</button>
    : page === 'connect' || page === 'market' ? <span className="muted">{t('scoped')}</span> : null

  function content() {
    if (error) return <div className="panel row"><p role="alert" className="warning">{t(error)}</p>
      <button onClick={() => refresh()}>{t('retry')}</button></div>
    if (!profile) return <p className="muted" role="status">{t('loading')}</p>
    switch (page) {
      case 'keys':
        return <section className="stack panel"><h2 className="row">{t('credential')} <span className="success">{t('active')}</span></h2>
          <p>{t('keyHelp')}</p><div className="row"><code>{profile.base_url}</code>
            <button onClick={() => setPage('connect')}>{t('connect')} →</button></div></section>
      case 'usage':
      case 'calls':
        return <section className="stack panel"><h2>{t('pending')}</h2>
          <p className="muted">{t(page === 'usage' ? 'noUsage' : 'noHistory')}</p></section>
      case 'settings':
        return <section className="stack panel">
          <div className="row">{t('language')} <LanguageButton {...props} /></div>
          <div className="row">{profile.display_name}<button onClick={logout}>{t('logout')}</button></div>
        </section>
    }
    if (!selected) return <section className="panel stack">
      <h2>{t('empty')}</h2><p className="muted">{t('ask')}</p>
      <div className="row"><code>{profile.base_url}</code>
        <button className="primary" onClick={() => refresh()}>{t('refresh')}</button></div>
    </section>
    if (page === 'connect') return <Connection session={session} profile={profile} selection={selection}
      language={props.language} t={t} change={change} confirmed={confirmedNow}
      refreshModels={() => refresh(true)}
      onConfirmed={value => { setChoice(selection); setConfirmed(value) }} />
    return <>
      {page === 'overview' && (confirmedNow ? <section className="panel stack">
        <div className="row"><h2>{t('summary')}</h2>
          <span className="success">✓ {t('confirmed')}</span></div>
        <div className="row"><b>{clientName(choice.client, t)} · {selected.id}</b><code>{profile.base_url}</code></div>
      </section> : <h2>{t('selectFirst')}</h2>)}
      <div className="catalog" role="group" aria-label={t('available')}>
        {models.map(model => <ModelCard key={model.id} model={model} t={t} select={() => openSetup(model.id)} />)}
      </div>
    </>
  }
  return <AppShell {...props} page={page} name={profile?.display_name || t('member')}
    navigate={setPage} action={action}>{content()}</AppShell>
}

export default function App() {
  const [language, setLanguage] = useState<Language>(() => navigator.language.startsWith('en') ? 'en' : 'zh')
  const [session, setSession] = useState<Session>()
  const [error, setError] = useState<Failure>()
  const login = useRef<AbortController | null>(null)
  const t = translate(language)
  const locale = { language, t, toggleLanguage: () => setLanguage(language === 'zh' ? 'en' : 'zh') }
  const logout = useCallback((reason?: Failure) => {
    login.current?.abort()
    session?.close()
    setSession(undefined)
    setError(reason)
  }, [session])

  useEffect(() => {
    document.documentElement.lang = language === 'zh' ? 'zh-CN' : 'en'
    document.title = t('workspace') + ' · Quota Hub'
  }, [language, t])
  useEffect(() => {
    const timer = session && window.setTimeout(() => logout('session_expired'), session.expiresAt - Date.now())
    const hide = () => logout()
    window.addEventListener('pagehide', hide)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener('pagehide', hide)
    }
  }, [session, logout])

  async function start(key: string) {
    setError(undefined)
    const controller = new AbortController()
    login.current = controller
    try {
      const opened = await signIn(key, controller.signal, logout)
      if (controller.signal.aborted) opened.close()
      else setSession(opened)
    } catch (error) {
      if (!controller.signal.aborted) setError(failure(error))
    }
  }
  return session ? <Workspace session={session} {...locale} logout={() => logout()} />
    : <Login {...locale} start={start} error={error} />
}
