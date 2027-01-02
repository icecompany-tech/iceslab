import type { ContourManifest } from '@/lib/contour'

export const manifest: ContourManifest = {
  routes: [
    { path: '/insights', wide: true, title: { ru: 'Инсайты', en: 'Insights' }, load: () => import('@/contours/insights/screens/InsightsPage') },
    { path: '/sessions', wide: true, nav: 'sessions', title: { ru: 'Сессии', en: 'Sessions' }, load: () => import.meta.env.MODE === 'paper-review'
      ? import('@/contours/paper-review/Sessions')
      : import('./screens/SessionsPage') },
    { path: '/http-stats', wide: true, nav: 'http-stats', title: { ru: 'Статистика HTTP', en: 'HTTP statistics' }, load: () => import.meta.env.MODE === 'paper-review'
      ? import('@/contours/paper-review/HttpStats')
      : import('./screens/HttpStatsPage') },
    { path: '/requests', wide: true, nav: 'requests', title: { ru: 'Запросы подписки', en: 'Subscription requests' }, load: () => import('@/contours/insights/screens/RequestsPage') },
    { path: '/devices', wide: true, nav: 'devices', title: { ru: 'Устройства', en: 'Devices' }, load: () => import('@/contours/insights/screens/DevicesPage') },
  ],
}
