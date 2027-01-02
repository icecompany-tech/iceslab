import type { ContourManifest } from '@/lib/contour'

export const manifest: ContourManifest = {
  routes:
    import.meta.env.MODE === 'paper-review'
      ? [
          { path: '/subscription/page', nav: 'page-design', wide: false, title: { ru: 'Страница', en: 'Page designer' }, load: () => import('./PageDesigner') },
          { path: '/admin/queues', nav: 'queues', wide: true, title: { ru: 'Очереди', en: 'Queues' }, load: () => import('./Queues') },
        ]
      : [],
}
