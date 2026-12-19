// @vitest-environment jsdom
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import countries from 'flag-icons/country.json'
import { Flag } from '@/ui/Flag/Flag'
import { FLAG_ASSETS } from '@/ui/Flag/flagAssets'

describe('Flag', () => {
  it('uses the local Swiss SVG with an accessible CH label', () => {
    render(<Flag code="ch" />)
    const flag = screen.getByRole('img', { name: 'CH' })
    expect(flag.getAttribute('src')).toContain('/ch.svg')
    expect(flag.getAttribute('class')).toBeTruthy()
  })

  it('has a local asset for every ISO country in flag-icons', () => {
    const isoCodes = countries.filter(country => country.iso).map(country => country.code.toUpperCase())
    expect(isoCodes).toHaveLength(249)
    expect(isoCodes.every(code => Boolean(FLAG_ASSETS[code]))).toBe(true)
  })

  it.each(['XX', 'ZZ'])('keeps %s as a readable fallback', code => {
    render(<Flag code={code} />)
    expect(screen.getByText(code).getAttribute('class')).toBeTruthy()
    expect(screen.queryByRole('img')).toBeNull()
  })

  it('keeps USA as an alias for US', () => {
    render(<Flag code="USA" />)
    expect(screen.getByRole('img', { name: 'USA' }).getAttribute('src')).toContain('/us.svg')
  })
})
