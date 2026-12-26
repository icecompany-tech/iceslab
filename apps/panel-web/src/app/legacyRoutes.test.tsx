// @vitest-environment jsdom
import { render, screen, waitFor } from '@testing-library/react'
import { createMemoryRouter, RouterProvider, useLocation } from 'react-router-dom'
import { describe, expect, it } from 'vitest'
import { LegacyRedirect } from './LegacyRedirect'
import { LEGACY_REDIRECTS } from './legacyRoutes'

function Destination() {
  const location = useLocation()
  return <output role="status" aria-label="location">{location.pathname}{location.search}{location.hash}</output>
}

describe('legacy route redirects', () => {
  it.each([
    ['/nodes/cascades/new', '/cascades/new'],
    ['/subscription/routes', '/routes'],
    ['/subscription/metadata', '/subscription/params'],
    ['/subscription/metadata/delivery', '/subscription/params'],
    ['/traffic/geo-sets', '/geo'],
    ['/traffic/named-outbounds', '/outbounds'],
  ])('%s resolves through the production redirect component', async (from, to) => {
    const redirect = LEGACY_REDIRECTS.find((route) => route.from === from)
    if (!redirect) throw new Error(`missing redirect ${from}`)
    const router = createMemoryRouter([
      { path: from, element: <LegacyRedirect to={redirect.to} /> },
      { path: to, element: <Destination /> },
    ], { initialEntries: [`${from}?q=1#keep`] })

    render(<RouterProvider router={router} />)
    await waitFor(() => expect(screen.getByRole('status', { name: 'location' }).textContent).toBe(`${to}?q=1#keep`))
    expect(router.state.historyAction).toBe('REPLACE')
  })

  it('moves a cascade id without treating it as a path fragment', async () => {
    const redirect = LEGACY_REDIRECTS.find((route) => route.from === '/nodes/cascades/:id')
    if (!redirect) throw new Error('missing cascade redirect')
    const router = createMemoryRouter([
      { path: '/nodes/cascades/:id', element: <LegacyRedirect to={redirect.to} /> },
      { path: '/cascades/:id', element: <Destination /> },
    ], { initialEntries: ['/nodes/cascades/cascade-42?tab=hosts#form'] })

    render(<RouterProvider router={router} />)
    await waitFor(() => expect(screen.getByRole('status', { name: 'location' }).textContent).toBe('/cascades/cascade-42?tab=hosts#form'))
    expect(router.state.historyAction).toBe('REPLACE')
  })

  it('rejects an unsafe id and an unknown path', () => {
    const cascade = LEGACY_REDIRECTS.find((route) => route.from === '/nodes/cascades/:id')
    expect(cascade).toBeDefined()
    expect(cascade?.to({ id: '.' })).toBeNull()
    expect(cascade?.to({ id: '..' })).toBeNull()
    expect(cascade?.to({ id: 'a/b' })).toBeNull()
    expect(cascade?.to({ id: 'a\\b' })).toBeNull()
    expect(LEGACY_REDIRECTS.some((route) => route.from === '/traffic/geo-sets/evil')).toBe(false)
    expect(LEGACY_REDIRECTS).toHaveLength(7)
  })
})
