import { useId } from 'react'
import { Dialog, DialogTrigger, Popover } from 'react-aria-components'
import { SearchList, SearchTrigger } from '@/ui/Select/SearchList'
import { useDialogPortal } from '@/ui/Dialog/useDialogPortal'
import { useLocale } from '@/lib/i18n'
import { countryFlag, localizedCountries } from '@/lib/old/countries'
import { Field } from '@/ui/Field/Field'
import { Flag } from '@/ui/Flag/Flag'
import { FLAGS } from '@/ui/Flag/flags'
import { Icon } from '@/ui/Icon/Icon'
import styles from '@/ui/Select/CountrySelect.module.css'

const UNSET = '-'

function CountryFlag({ code }: { code: string }) {
  if (code === UNSET) return null
  const flag = countryFlag(code)
  if (!FLAGS[code] && !flag) return null
  return <span aria-hidden="true">{FLAGS[code] ? <Flag code={code} /> : flag}</span>
}

interface CountrySelectProps {
  value: string
  label: string
  labelHidden?: boolean
  placeholder: string
  search: string
  empty: string
  onChange: (code: string) => void
}

export function CountrySelect({ value, label, labelHidden, placeholder, search, empty, onChange }: CountrySelectProps) {
  const { locale } = useLocale()
  const selectedLabelId = useId()
  const { attach, container } = useDialogPortal()
  const countries = localizedCountries(locale)
  const selected = countries.find(country => country.value === value)
  const choices = [
    { value: UNSET, label: placeholder },
    ...(value && !selected ? [{ value, label: value }] : []),
    ...countries,
  ].map(({ value: id, label: name }) => ({ id, name, text: id === UNSET ? name : name + ' ' + id }))
  return <Field label={label} labelHidden={labelHidden}>{a11y => <div ref={attach}>
    <DialogTrigger>
      <SearchTrigger {...a11y} aria-describedby={selectedLabelId} className={styles.trigger} aria-label={label}>
        <CountryFlag code={value || UNSET} />
        <span id={selectedLabelId} className={styles.name}>{selected?.label ?? (value || placeholder)}</span>
        <Icon name="chevronDown" size="md" />
      </SearchTrigger>
      <Popover UNSTABLE_portalContainer={container} className={styles.popover} placement="bottom start" offset={5}>
        <Dialog aria-label={label} className={styles.dialog}>{({ close }) => <SearchList options={choices} texts={{ label, search, empty }}
          selection={{ ids: [value || UNSET], onSelect: id => { onChange(id === UNSET ? '' : id); close() } }}
          classes={{ search: styles.search, input: styles.input, list: styles.list, empty: styles.empty, option: styles.option }}
          render={{ option: item => <><CountryFlag code={item.id} /><span className={styles.name}>{item.name}</span>{item.id !== UNSET && <small>{item.id}</small>}</> }} />}</Dialog>
      </Popover>
    </DialogTrigger>
  </div>}</Field>
}
