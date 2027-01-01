// @vitest-environment jsdom
import { within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { subscriptionCard } from '@/contours/users/lib/subscriptionCard'
import { qrSvg } from '@/lib/qr'

const address = 'https://new.example.test:8443/profiles/a_B-12345?protocols=xray'
it('keeps the personal address, QR, cutoff and offline instructions together', () => {
  for (const locale of ['ru', 'en'] as const) {
    const doc = new DOMParser().parseFromString(subscriptionCard(address, '2027-01-15', locale), 'text/html')
    expect(doc.documentElement.lang).toBe(locale)
    const page = within(doc.body)
    expect(page.getByText(address).textContent).toBe(address)
    expect(page.getByRole('img', { hidden: true }).innerHTML).toContain(qrSvg(address).path)
    expect(page.getByText('2027-01-15').getAttribute('datetime')).toBe('2027-01-15')
    expect(page.getAllByRole('listitem', { hidden: true })).toHaveLength(3)
    expect(doc.head.innerHTML).toContain("default-src 'none'")
    expect(doc.documentElement.outerHTML).not.toMatch(/<(script|iframe|img|link|form)\b|\s(href|src)=/i)
  }
})
it('refuses ambiguous dates and destinations', () => {
  for (const day of ['', '2027-02-29', '2027-11-31', '<img>']) {
    expect(() => subscriptionCard(address, day, 'ru')).toThrow()
  }
  for (const url of ['http://new.example.test/sub/testuser', 'https://u@evil.test/sub/testuser', 'https://new.example.test/sub/../testuser', address+'#x', address+'&q=1', 'javascript:alert(1)', address+'<script>']) {
    expect(() => subscriptionCard(url, '2027-01-15', 'en')).toThrow()
  }
})
