import { componentsOfEngine, type CoreArch, type CoreComponent, type NodeCoreVersions } from '@iceslab/shared'
import { useId } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useHysteriaReleases } from '@/contours/nodes/hooks/useHysteriaReleases'
import styles from '@/contours/nodes/components/nodes.module.css'
import { DICT } from '@/contours/nodes/dict'
import { corePickable } from '@/contours/nodes/lib/nodeCreateForm'
import { useDict, useLocale } from '@/lib/i18n'
import { coreVersionChoices } from '@/lib/old/coreVersions'
import { isApiError } from '@/lib/net/errors'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { choicesQueryKey, getCoreChoices } from '@/lib/domain/coreCatalog'

export function CoreVersions({ selected, value, onChange, refusal, arch }: {
  selected: string
  value: NodeCoreVersions
  onChange: (next: NodeCoreVersions) => void
  refusal: readonly string[] | null
  arch?: CoreArch
}) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const t = (ru: string, en: string) => locale === 'ru' ? ru : en
  const id = useId()
  const releases = useHysteriaReleases(selected === 'hysteria')
  const xray = useQuery({ queryKey: [...choicesQueryKey, 'xray', arch], queryFn: () => getCoreChoices('xray', arch), enabled: selected === 'xray', retry: false })
  const oldXray = isApiError(xray.error) && xray.error.status === 404
  const components = componentsOfEngine(selected)
  const change = (component: CoreComponent, release: string) => {
    const next = { ...value }
    if (release) next[component] = release
    else delete next[component]
    onChange(next)
  }
  return <section className={styles.versions} aria-label={words.coreVersionsTitle}>
    <h3 className={styles.subTitle}>{words.coreVersionsTitle}</h3>
    {refusal && <Banner tone="danger" title={words.coreVersionsRefused}>{refusal.map(line => <div key={line}>{line}</div>)}</Banner>}
    {!components.length && <p className={styles.note}>{words.coreVersionsNone}</p>}
    {components.map(component => {
      if (!corePickable(component)) return <p key={component} className={styles.note}>{component} · {words.coreVersionBuilt}</p>
      const pin = value[component] ?? ''
      if (component === 'xray' && !xray.data && !oldXray) return <div key={component}>
        {xray.isError ? <><p role="alert">{t('Версии Xray не загрузились', 'Xray versions could not be loaded')}</p>
          <Button onClick={() => void xray.refetch()}>{t('Повторить', 'Retry')}</Button></>
          : <p role="status">{t('Загружаем версии Xray…', 'Loading Xray versions…')}</p>}
        {pin && <p className={styles.note}>{pin.split('@').at(-1)} · {t('Выбор сохранён', 'Selection retained')}</p>}
      </div>
      const choices = component === 'xray' && xray.data
        ? [
          ...(xray.data.recommended ? [{ value: '', v: xray.data.recommended, kind: 'recommended' as const, blocked: null }] : []),
          ...xray.data.releases.map(r => ({ value: r.label, v: r.version,
            kind: r.label === xray.data.recommended ? 'pinCurrent' as const : 'pin' as const, blocked: null })),
        ] : coreVersionChoices(component)
      if (component === 'hysteria' && releases.data) {
        const recommended = releases.data.recommended
        for (const choice of choices) {
          if (choice.kind === 'recommended') choice.v = recommended
          else choice.kind = choice.value === recommended ? 'pinCurrent' : 'pin'
        }
        for (const r of releases.data.releases) choices.push({ value: r.label, v: r.label, kind: r.label === recommended ? 'pinCurrent' : 'pin', blocked: null })
      }
      return <fieldset key={component} className={styles.versionChoices}>
        <legend>{component}</legend>
        {choices.map(choice => <label key={choice.value} className={styles.versionChoice}>
          <input type="radio" name={id + component} checked={pin === choice.value} disabled={choice.blocked !== null}
            onChange={() => change(component, choice.value)} />
          <span>{words.coreChoice[choice.kind](choice.v)}
            {choice.blocked && <small>{words.coreClosed(choice.v, words.coreBlocked[choice.blocked.kind], choice.blocked.reason)}</small>}
          </span>
        </label>)}
        {pin && !choices.some(choice => choice.value === pin) && <label className={styles.versionChoice}>
          <input type="radio" name={id + component} checked disabled readOnly />
          <span>{pin.split('@').at(-1)} · {t('Текущий выбор, недоступен для нового назначения', 'Current selection, unavailable for new assignments')}</span>
        </label>}
      </fieldset>
    })}
    <p className={styles.note}>{(selected === 'xray' && xray.data) || (selected === 'hysteria' && releases.data)
      ? t('Рекомендуемая следует каталогу, закреплённая остаётся до вашего решения. Выбор используется при установке.',
        'Recommended follows the catalogue. A pin stays in place until you change it. This selection is used at installation.')
      : words.coreChoiceNote}</p>
  </section>
}
