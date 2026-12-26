import { generatePath } from 'react-router-dom'

export interface LegacyRedirect {
  from: string
  to: (params: Readonly<Record<string, string | undefined>>) => string | null
}

export const LEGACY_REDIRECTS: readonly LegacyRedirect[] = [
  { from: '/nodes/cascades/new', to: () => '/cascades/new' },
  { from: '/nodes/cascades/:id', to: ({ id }) => validCascadeId(id) ? generatePath('/cascades/:id', { id }) : null },
  { from: '/subscription/routes', to: () => '/routes' },
  { from: '/subscription/metadata', to: () => '/subscription/params' },
  { from: '/subscription/metadata/delivery', to: () => '/subscription/params' },
  { from: '/traffic/geo-sets', to: () => '/geo' },
  { from: '/traffic/named-outbounds', to: () => '/outbounds' },
]

function validCascadeId(id: string | undefined): id is string {
  return Boolean(id && id !== '.' && id !== '..' && !/[\\/]/.test(id))
}
