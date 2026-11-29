import type { ContourManifest } from '@/lib/contour'

export const manifest: ContourManifest = {
  routes: [
    { path: '/routes', wide: true, nav: 'routes', title: { ru: 'Маршруты', en: 'Routes' }, load: () => import('@/contours/traffic/screens/RoutesPage') },
    { path: '/outbounds', wide: true, nav: 'outbounds', title: { ru: 'Выходы', en: 'Outbounds' }, load: () => import('@/contours/traffic/screens/OutboundsPage') },
    { path: '/geo', wide: true, nav: 'geo', title: { ru: 'Гео-наборы', en: 'Geo sets' }, load: () => import('@/contours/traffic/screens/GeoSetsPage') },
    { path: '/rule-sets', wide: true, nav: 'rule-sets', title: { ru: 'Наборы правил', en: 'Rule sets' }, load: () => import.meta.env.MODE === 'paper-review'
      ? import('@/contours/paper-review/RuleSets')
      : import('@/contours/traffic/screens/RuleSetsPage') },
    { path: '/dns', wide: true, nav: 'dns', title: { ru: 'DNS', en: 'DNS' }, load: () => import.meta.env.MODE === 'paper-review'
      ? import('@/contours/paper-review/Dns')
      : import('@/contours/traffic/screens/DnsPage') },
    { path: '/dns/:id', wide: true, nav: 'dns', title: { ru: 'DNS', en: 'DNS' }, load: () => import('@/contours/traffic/screens/DnsPage') },
    { path: '/torrents', wide: true, nav: 'torrents', title: { ru: 'Торренты', en: 'Torrents' }, load: () => import.meta.env.MODE === 'paper-review'
      ? import('@/contours/paper-review/Torrents')
      : import('@/contours/traffic/screens/TorrentsPage') },
  ],
}
