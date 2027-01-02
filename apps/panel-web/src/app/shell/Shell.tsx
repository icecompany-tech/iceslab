import { Suspense, useEffect, useRef, useState } from 'react'
import { Outlet, useLocation } from 'react-router-dom'
import { routeAt } from '@/app/contours'
import styles from '@/app/shell/Shell.module.css'
import { Sidebar } from '@/app/shell/Sidebar'
import { Topbar } from '@/app/shell/Topbar'
import { useDict, useLocale } from '@/lib/i18n'
import { Icon } from '@/ui/Icon/Icon'

const DICT = {
  ru: { openPanel: 'Открыть правую панель', closePanel: 'Закрыть правую панель', panel: 'Правая панель', menu: 'Меню' },
  en: { openPanel: 'Open the right panel', closePanel: 'Close the right panel', panel: 'Right panel', menu: 'Menu' },
}

export function Shell() {
  const [panelOpen, setPanelOpen] = useState(false)
  const { pathname } = useLocation()
  const [menu, setMenu] = useState({ pathname, open: false })
  if (menu.pathname !== pathname) setMenu({ pathname, open: false })
  const menuOpen = menu.pathname === pathname && menu.open
  const { locale } = useLocale()
  const words = useDict(DICT)
  const title = routeAt(pathname)?.title?.[locale] ?? ''
  // Reset the center on navigation while keeping the menu at its current scroll position.
  const main = useRef<HTMLElement>(null)
  useEffect(() => {
    main.current?.scrollTo?.({ top: 0 })
  }, [pathname])
  // The open panel closes by Esc, by a press outside it and by its button (owner 10.11).
  const panel = useRef<HTMLElement>(null)
  const opener = useRef<HTMLButtonElement>(null)
  useEffect(() => {
    if (!panelOpen) return
    // Let the underlying control receive the click before closing changes its position.
    const onClick = (event: MouseEvent) => {
      const target = event.target
      if (!(target instanceof Node) || panel.current?.contains(target) || opener.current?.contains(target)) return
      if (target instanceof Element && main.current?.contains(target) && target.closest('label, button, input, select, textarea')) return
      setPanelOpen(false)
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) {
        setPanelOpen(false)
        opener.current?.focus({ preventScroll: true })
      }
    }
    document.addEventListener('click', onClick)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('click', onClick)
      document.removeEventListener('keydown', onKey)
    }
  }, [panelOpen])

  return (
    <div className={styles.shell}>
      <Topbar title={title} />
      <div className={styles.body}>
        <button type="button" className={styles.menuButton} aria-expanded={menuOpen} onClick={() => setMenu({ pathname, open: !menuOpen })}>
          {words.menu}
        </button>
        <Sidebar />
        <main ref={main} className={styles.main}>
          <div className={`${styles.center} ${routeAt(pathname)?.wide ? styles.wide : ''}`}>
            <Suspense>
              <Outlet />
            </Suspense>
          </div>
        </main>
        <aside className={styles.rail}>
          <button ref={opener} type="button" className={styles.railButton} aria-label={words.openPanel} aria-expanded={panelOpen} onClick={() => setPanelOpen(true)}>
            <Icon name="panelOpen" size="xl" />
          </button>
        </aside>
        {panelOpen && (
          <aside ref={panel} className={styles.panel} aria-label={words.panel}>
            <button type="button" className={styles.railButton} aria-label={words.closePanel} autoFocus onClick={() => setPanelOpen(false)}>
              <Icon name="panelClose" size="xl" />
            </button>
          </aside>
        )}
      </div>
    </div>
  )
}
