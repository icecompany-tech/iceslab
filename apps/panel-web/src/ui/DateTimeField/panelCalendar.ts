// The panel's calendar controls always receive ru-RU or en-US from I18nProvider.
// Both locales use Gregorian dates. Keep the package's time-zone and date arithmetic.
export * from '@internationalized/date'
import { GregorianCalendar } from '@internationalized/date'

export function createCalendar() {
  return new GregorianCalendar()
}
