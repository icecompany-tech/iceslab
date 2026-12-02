import type { ContourManifest } from '@/lib/contour'

const title = { ru: 'Каталог ядер', en: 'Core catalogue' }
export const manifest: ContourManifest = {
  routes: [
    { path: '/core-releases', nav: 'core-releases', title, wide: true, load: () => import('./InventoryPage') },
    { path: '/core-releases/hysteria', nav: 'core-releases', title, wide: true, load: () => import('./ReleasesPage') },
    { path: '/core-releases/custom', nav: 'core-releases', title, wide: true, load: () => import('./CustomPage') },
    { path: '/core-releases/custom/:id', nav: 'core-releases', title, wide: true, load: () => import('./CustomPage') },
    { path: '/core-releases/:catalogId', nav: 'core-releases', title, wide: true, load: () => import('./ManagedPage') },
  ],
}
