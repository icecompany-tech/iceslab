import type { ContourManifest } from '@/lib/contour'

const title = { ru: 'Учётка', en: 'Account' }

export const manifest: ContourManifest = {
  routes: [
    { path: '/account', wide: true, title, load: () => import('@/contours/account/screens/AccountPage') },
    { path: '/account/tokens/new', wide: true, title, load: () => import('@/contours/account/screens/TokenFormPage') },
  ],
}
