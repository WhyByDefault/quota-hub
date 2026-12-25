import { useEffect, useLayoutEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import type { Language, Translate } from './i18n.ts'

const pages = ['overview', 'accounts', 'market', 'connect', 'usage'] as const
const memberPages = ['market', 'connect', 'usage'] as const
export type Page = typeof pages[number]

const icons: Record<Page, string> = {
  overview: 'M3 3h7v7H3z M14 3h7v4h-7z M3 14h7v7H3z M14 11h7v10h-7z',
  market: 'M12 2 2 7l10 5 10-5z M2 12l10 5 10-5 M2 17l10 5 10-5',
  accounts: 'M14 14a6 6 0 1 0-4-4l-8 8v4h4v-3h3v-3h3z M16 7h.01',
  connect: 'm3 5 7 7-7 7 M13 19h8',
  usage: 'M4 20v-8 M12 20V3 M20 20V8',
}

export interface LocaleProps {
  language: Language
  toggleLanguage: () => void
  t: Translate
}

export function LanguageButton({ language, toggleLanguage, t }: LocaleProps) {
  const target = language === 'zh' ? 'English' : '中文'
  return <button type="button" onClick={toggleLanguage} aria-label={t('language') + ' · ' + target}>{target}</button>
}

export function Logo() {
  return <div className="logo"><svg width="19" height="19" viewBox="0 0 20 20" aria-hidden="true">
    <path fill="currentColor" fillRule="evenodd" d="M1 1h18v18H1z M3 17h14V3z" />
  </svg>Quota Hub</div>
}

interface ShellProps extends LocaleProps {
  title?: string
  admin?: boolean
  name: string
  page: Page
  navigate: (page: Page) => void
  logout: () => void
  children: ReactNode
  action?: ReactNode
}

export function AppShell(props: ShellProps) {
  const { name, page, navigate, logout, t, children, action } = props
  const visiblePages = props.admin ? pages : memberPages
  const dialog = useRef<HTMLDialogElement>(null)
  const heading = useRef<HTMLHeadingElement>(null)
  const [open, setOpen] = useState(false)
  const trigger = useRef<HTMLElement | null>(null)

  useLayoutEffect(() => {
    heading.current?.focus({ preventScroll: true })
    window.scrollTo(0, 0)
  }, [page])

  useLayoutEffect(() => {
    if (!open) return
    const current = dialog.current!
    current.showModal()
    current.querySelector<HTMLButtonElement>('[aria-current="page"]')?.focus()
    return () => {
      current.close()
      trigger.current?.focus({ preventScroll: true })
      trigger.current = null
    }
  }, [open])

  useEffect(() => {
    function onKey(event: KeyboardEvent) {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        if (event.repeat) return
        if (!open && document.activeElement instanceof HTMLElement) trigger.current = document.activeElement
        setOpen(!open)
      } else if (open && !event.ctrlKey && !event.metaKey && !event.altKey && /^[1-5]$/.test(event.key) && Number(event.key) <= visiblePages.length) {
        event.preventDefault()
        setOpen(false)
        navigate(visiblePages[Number(event.key) - 1]!)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [open, navigate, visiblePages])

  function links(shortcuts: boolean) {
    return <nav aria-label={t('workspace')}>
      {visiblePages.map((id, index) => <button key={id} aria-current={id === page ? 'page' : undefined}
        onClick={() => { setOpen(false); navigate(id) }}>
        <svg width="18" height="18" viewBox="0 0 24 24" stroke="currentColor" strokeWidth="1.45"
          strokeLinecap="round" strokeLinejoin="round" fill="none" aria-hidden="true"><path d={icons[id]} /></svg>
        {t(id)}
        {shortcuts && <kbd>{index + 1}</kbd>}
      </button>)}
    </nav>
  }

  return <div className="shell">
    <aside className="stack">
      <Logo />
      <button className="jump" onClick={event => { trigger.current = event.currentTarget; setOpen(true) }}
        aria-haspopup="dialog" aria-keyshortcuts="Control+k Meta+k">
        {t('jump')} <kbd>⌘ / Ctrl K</kbd>
      </button>
      <span className="muted">{t('workspace')}</span>
      {links(false)}
      <div className="user muted">{name}{!props.admin && ' · ' + t('member')}</div>
    </aside>
    <header className="row">
      <button className="mobile-menu" aria-haspopup="dialog"
        onClick={event => { trigger.current = event.currentTarget; setOpen(true) }}>{t('menu')}</button>
      <div className="crumb muted">{t('workspace')}　 /　 {t(page)}</div>
      <div className="inline">
        <span className="identity muted">{name}</span>
        <LanguageButton {...props} />
        <button onClick={logout}>{t('logout')}</button>
      </div>
    </header>
    <main className="stack">
      <div className="row title">
        <h1 tabIndex={-1} ref={heading}>{props.title ?? t(page)}</h1>
        {action}
      </div>
      {children}
    </main>
    <dialog ref={dialog} aria-labelledby="jump-title" onCancel={event => { event.preventDefault(); setOpen(false) }}
      onClick={event => { if (event.target === event.currentTarget) setOpen(false) }}>
      <div className="panel stack">
        <div className="row"><h2 id="jump-title">{t('jump')}</h2>
          <button onClick={() => setOpen(false)}>{t('close')} <kbd>Esc</kbd></button>
        </div>
        {links(true)}
      </div>
    </dialog>
  </div>
}
