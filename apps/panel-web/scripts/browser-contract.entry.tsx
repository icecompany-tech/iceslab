import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot } from 'react-dom/client'
import { BrowserRouter } from 'react-router-dom'
import SubscriptionPageEditor from '@/contours/subscription/screens/SubscriptionPageEditor'
import UsersPage from '@/contours/users/screens/UsersPage'
import HostsPage from '@/contours/hosts/screens/HostsPage'
import ProfilesPage from '@/contours/profiles/screens/ProfilesPage'
import NodesPage from '@/contours/nodes/screens/NodesPage'
import CascadesPage from '@/contours/cascades/screens/CascadesPage'
import { ClockProvider } from '@/lib/clock'
import { LocaleProvider } from '@/lib/i18n'
import { ToastProvider } from '@/ui/Toast/Toast'
import '@/ui/tokens.css'
import '@/ui/base.css'

const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 10_000 } } })
const settings = {
  brandName: 'Synthetic QA',
  subscriptionProfileTitle: 'Synthetic subscription',
  subscriptionPageLocale: 'en',
  subscriptionPageApps: ['telegram', 'v2rayng'],
  subscriptionPageAppOptions: [
    { id: 'telegram', name: 'Telegram', platforms: ['ios', 'android', 'windows', 'macos'] },
    { id: 'v2rayng', name: 'v2rayNG', platforms: ['android'] },
    { id: 'manual', name: 'Manual setup', platforms: ['ios', 'android', 'windows', 'macos', 'linux'] },
  ],
  subscriptionDeadTexts: { expired: { ru: '', en: '' }, limited: { ru: '', en: '' }, disabled: { ru: '', en: '' } },
}

const query = new URLSearchParams(window.location.search)
const screen = query.get('screen') ?? 'subscription'
const locale = query.get('lang') === 'en' ? 'en' : 'ru'
const pages = {
  users: <UsersPage />,
  hosts: <HostsPage />,
  profiles: <ProfilesPage />,
  nodes: <NodesPage />,
  cascades: <CascadesPage />,
  subscription: <SubscriptionPageEditor />,
} as const
const page = pages[screen as keyof typeof pages] ?? pages.subscription
void settings
createRoot(document.getElementById('root')!).render(
  <ClockProvider value={() => Date.parse('2026-12-15T00:00:00Z')}>
    <LocaleProvider locale={locale} setLocale={() => {}}>
      <BrowserRouter>
        <QueryClientProvider client={client}>
          <ToastProvider closeLabel={locale === 'en' ? 'Close' : 'Закрыть'}>{page}</ToastProvider>
        </QueryClientProvider>
      </BrowserRouter>
    </LocaleProvider>
  </ClockProvider>,
)
