import type { ContourManifest } from '@/lib/contour'

export const manifest: ContourManifest = {
  routes: ['/queues', '/queues/:name'].map((path) => ({
    path, nav: 'queues', wide: true, title: { ru: 'Очереди', en: 'Queues' }, load: () => import('./Queues'),
  })),
}
