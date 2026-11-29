import { Autocomplete, Button, Input, ListBox, ListBoxItem, Popover, Select, SelectValue, TextField, useFilter } from 'react-aria-components'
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
  const { contains } = useFilter({ sensitivity: 'base' })
  const countries = localizedCountries(locale)
  const selected = countries.find((country) => country.value === value)
  const options = [
    { value: UNSET, label: placeholder },
    ...(value && !selected ? [{ value, label: value }] : []),
    ...countries,
  ]

  return <Field label={label} labelHidden={labelHidden}>{(a11y) => (
    <Select aria-label={label}
      value={value || UNSET}
      onChange={(key) => onChange(key === UNSET ? '' : String(key))}>
      <Button {...a11y} className={styles.trigger}>
        <CountryFlag code={value || UNSET} />
        <SelectValue className={styles.name}>{selected?.label ?? (value || placeholder)}</SelectValue>
        <Icon name="chevronDown" size="md" />
      </Button>
      <Popover className={styles.popover} placement="bottom start" offset={5}>
        <Autocomplete filter={(name, term) => contains(name, term.trim())}>
          <TextField aria-label={search} className={styles.search} autoFocus>
            <Input role="searchbox" className={styles.input} placeholder={search} />
          </TextField>
          <ListBox className={styles.list} aria-label={label} renderEmptyState={() => <div className={styles.empty}>{empty}</div>}>
            {options.map(({ value: code, label }) => (
              <ListBoxItem key={code} id={code} textValue={code === UNSET ? label : `${label} ${code}`} className={styles.option}>
                <CountryFlag code={code} />
                <span className={styles.name}>{label}</span>
                {code !== UNSET && <small>{code}</small>}
              </ListBoxItem>
            ))}
          </ListBox>
        </Autocomplete>
      </Popover>
    </Select>
  )}</Field>
}
