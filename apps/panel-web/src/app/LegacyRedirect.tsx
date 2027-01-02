import { Navigate, useLocation, useParams } from 'react-router-dom'
import type { LegacyRedirect as LegacyRedirectRoute } from '@/app/legacyRoutes'

export function LegacyRedirect({ to }: { to: LegacyRedirectRoute['to'] }) {
  const location = useLocation()
  const target = to(useParams())
  return <Navigate to={target ? { pathname: target, search: location.search, hash: location.hash } : '/'} replace />
}
