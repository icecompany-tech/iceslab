import type { ContourManifest } from '@/lib/contour'

const params = { ru: 'Параметры подписки', en: 'Subscription parameters' }
const delivery = { ru: 'Выдача', en: 'Delivery' }
const templates = { ru: 'Шаблоны', en: 'Templates' }

export const manifest: ContourManifest = {
  routes: [
    ...(import.meta.env.MODE === 'paper-review' ? [] : [{
      path: '/subscription/page', nav: 'page-design', wide: true,
      title: { ru: 'Страница подписки', en: 'Subscription page' },
      load: () => import('@/contours/subscription/screens/SubscriptionPageEditor'),
    }] as const),
    { path: '/subscription/params', nav: 'subscription-params', wide: true, title: params, load: () => import('@/contours/subscription/screens/ParamsPage') },
    { path: '/subscription/delivery', wide: true, nav: 'delivery', title: delivery, load: () => import('@/contours/subscription/screens/DeliveryPage') },
    { path: '/subscription/templates', wide: true, nav: 'templates', title: templates, load: () => import('@/contours/subscription/screens/TemplatesPage') },
    { path: '/subscription/templates/new', wide: true, nav: 'templates', title: templates, load: () => import('@/contours/subscription/screens/TemplateEditPage') },
    { path: '/subscription/templates/:id', wide: true, nav: 'templates', title: templates, load: () => import('@/contours/subscription/screens/TemplateEditPage') },
  ],
}
