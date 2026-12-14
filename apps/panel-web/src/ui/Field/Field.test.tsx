// @vitest-environment jsdom
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { LocaleProvider } from '@/lib/i18n'
import { Field, Input } from './Field'

describe('required field cues', () => {
  it.each([['en', 'Required'], ['ru', 'Обязательно']] as const)('keeps the name, focus and help stable in %s', (locale, cue) => {
    const field = (value?: string | null, error?: string) => (
      <LocaleProvider locale={locale} setLocale={() => {}}>
        <Field label="Name" requiredValue={value} hint="Example" error={error}>
          {props => <Input {...props} value={value ?? ''} onChange={() => {}} />}
        </Field>
      </LocaleProvider>
    )
    const { rerender } = render(field(null))
    const input = screen.getByRole('textbox', { name: 'Name' })
    input.focus()
    expect(input.getAttribute('aria-required')).toBe('true')
    expect(input.getAttribute('aria-invalid')).toBeNull()
    expect(screen.getByText(cue)).toBeTruthy()
    rerender(field('  '))
    expect(screen.getByText(cue)).toBeTruthy()
    rerender(field('paris'))
    expect(screen.queryByText(cue)).toBeNull()
    expect(document.activeElement).toBe(input)
    expect(input.getAttribute('aria-describedby')).toBe(screen.getByText('Example').id)
    rerender(field('', 'Enter a name'))
    expect(screen.queryByText(cue)).toBeNull()
    expect(input.getAttribute('aria-invalid')).toBe('true')
    expect(input.getAttribute('aria-describedby')).toBe(screen.getByText('Enter a name').id)
    rerender(field())
    expect(input.getAttribute('aria-required')).toBeNull()
    expect(screen.queryByText(cue)).toBeNull()
  })
})
