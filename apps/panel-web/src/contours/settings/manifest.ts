import type { ContourManifest } from '@/lib/contour'

export const manifest: ContourManifest = {
  routes: [{ path: '/settings', wide: true, nav: 'settings', title: { ru: 'Настройки', en: 'Settings' }, load: () => import('@/contours/settings/screens/SettingsPage') }],
}
