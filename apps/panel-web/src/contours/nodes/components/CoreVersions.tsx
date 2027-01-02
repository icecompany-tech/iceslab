import { componentsOfEngine, type CoreArch, type CoreComponent, type NodeCoreVersions } from '@iceslab/shared'
import { useId } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useHysteriaReleases } from '@/contours/nodes/hooks/useHysteriaReleases'
import styles from '@/contours/nodes/components/nodes.module.css'
import { DICT } from '@/contours/nodes/dict'
import { corePickable } from '@/contours/nodes/lib/nodeCreateForm'
import { useDict, useLocale } from '@/lib/i18n'
import { coreVersionChoices, type CoreVersionChoice } from '@/lib/old/coreVersions'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { adapterName, catalogAdapters, choicesQueryKey, getCoreChoices, isManagedAdapter, missingChoicesApi } from '@/lib/domain/coreCatalog'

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
  const managed = isManagedAdapter(selected)
  const spec = managed ? catalogAdapters[selected] : undefined
  const engineName = managed ? adapterName(selected) : selected
  const supported = !spec || !arch || spec.arches.includes(arch)
  const query = useQuery({ queryKey: [...choicesQueryKey, selected, 'sources', arch],
    queryFn: () => getCoreChoices(selected, arch, true), enabled: managed && supported, retry: false })
  const sources = new Map(query.data?.sources?.map(source => [source.id, source.name]))
  const sourceName = (label: string) => {
    const separator = label.indexOf('@')
    if (separator < 0) return sources.get(selected) ?? engineName
    const sourceId = label.slice(0, separator)
    return sources.get(sourceId) ?? sourceId
  }
  const retainedLabel = (label: string) => label.includes('@') ? sourceName(label) + ' · ' + label.split('@')[1] : label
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
      const fromCatalog = component === spec?.component
      if (fromCatalog && !supported) return <div key={component} className={styles.note}>
        <p>{t('Для этой архитектуры нет пакетов', 'No packages for this architecture')} · {engineName} · {arch}</p>
        {pin && <p>{retainedLabel(pin)} · {t('Выбор сохранён', 'Selection retained')}</p>}
      </div>
      if (fromCatalog && !query.data && !missingChoicesApi(query.error, selected)) return <div key={component}>
        {query.isError ? <><p role="alert">{t('Версии ' + engineName + ' не загрузились', engineName + ' versions could not be loaded')}</p>
          <Button onClick={() => void query.refetch()}>{t('Повторить', 'Retry')}</Button></>
          : <p role="status">{t('Загружаем версии ' + engineName + '…', 'Loading ' + engineName + ' versions…')}</p>}
        {pin && <p className={styles.note}>{retainedLabel(pin)} · {t('Выбор сохранён', 'Selection retained')}</p>}
      </div>
      const catalog = fromCatalog ? query.data : undefined
      const choices: (CoreVersionChoice & { detail?: string })[] = catalog
        ? catalog.releases.map(release => ({
          value: release.label, v: release.version, blocked: null,
          kind: release.label === catalog.recommended ? 'pinCurrent' : 'pin',
          detail: [sourceName(release.label), ...(!arch ? release.arches : [])].join(' · '),
        }))
        : coreVersionChoices(component)
      if (catalog?.recommended) choices.unshift({
        value: '', v: catalog.recommended, kind: 'recommended', blocked: null,
        detail: choices.find(choice => choice.value === catalog.recommended)?.detail ?? sourceName(''),
      })
      if (component === 'hysteria' && releases.data) {
        const recommended = releases.data.recommended
        const defaultIndex = choices.findIndex(choice => choice.kind === 'recommended')
        if (defaultIndex >= 0 && !recommended) choices.splice(defaultIndex, 1)
        for (const choice of choices) {
          if (choice.kind === 'recommended' && recommended) choice.v = recommended
          else choice.kind = choice.value === recommended ? 'pinCurrent' : 'pin'
        }
        for (const r of releases.data.releases) choices.push({ value: r.label, v: r.label, kind: r.label === recommended ? 'pinCurrent' : 'pin', blocked: null })
      }
      return <fieldset key={component} className={styles.versionChoices}>
        <legend>{component}</legend>
        {component === 'hysteria' && releases.data?.recommended === null && <p className={styles.note}>
          {t('Версия по умолчанию недоступна. Выберите версию для установки.', 'The default release is unavailable. Choose a version to install.')}
        </p>}
        {choices.map(choice => <label key={choice.value} className={styles.versionChoice}>
          <input type="radio" name={id + component} checked={pin === choice.value} disabled={choice.blocked !== null}
            onChange={() => change(component, choice.value)} />
          <span>{words.coreChoice[choice.kind](choice.v)}
            {choice.detail && <small>{choice.detail}</small>}
            {choice.blocked && <small>{words.coreClosed(choice.v, words.coreBlocked[choice.blocked.kind], choice.blocked.reason)}</small>}
          </span>
        </label>)}
        {pin && !choices.some(choice => choice.value === pin) && <label className={styles.versionChoice}>
          <input type="radio" name={id + component} checked disabled readOnly />
          <span>{fromCatalog ? retainedLabel(pin) : pin.split('@').at(-1)} · {t('Текущий выбор, недоступен для нового назначения', 'Current selection, unavailable for new assignments')}</span>
        </label>}
      </fieldset>
    })}
    <p className={styles.note}>{(managed && query.data) || (selected === 'hysteria' && releases.data)
      ? t('Рекомендуемая следует каталогу, закреплённая остаётся до вашего решения. Выбор используется при установке.',
        'Recommended follows the catalogue. A pin stays in place until you change it. This selection is used at installation.')
      : words.coreChoiceNote}</p>
  </section>
}
