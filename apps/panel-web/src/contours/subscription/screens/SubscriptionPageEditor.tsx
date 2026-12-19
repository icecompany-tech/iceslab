import { useEffect, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { useDict, useLocale, type Locale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { api } from '@/lib/old/api'
import type { ClientId, PlatformId } from '@iceslab/shared'
import type { AdminSettings, DeadTexts } from '@/lib/old/settings'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Field, Input } from '@/ui/Field/Field'
import { Select } from '@/ui/Select/Select'
import { QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'
import { useDraftLeave } from '@/ui/Dialog/useDraftLeave'
import { useToast } from '@/ui/Toast/useToast'
import { useSaveSettings, useSettings, type PreviewState } from '@/contours/subscription/hooks/useSubscription'
import { previewPath } from '@/contours/subscription/lib/previewPath'
import styles from './SubscriptionPageEditor.module.css'

const states: readonly PreviewState[] = ['active', 'expiring', 'expired', 'limited', 'disabled']
const platformNames: Record<Exclude<PlatformId, 'router'>, string> = {
  ios: 'iPhone, iPad', android: 'Android', windows: 'Windows', macos: 'macOS',
  linux: 'Linux', androidtv: 'Android TV', appletv: 'Apple TV',
}

const deadStates = ['expired', 'limited', 'disabled'] as const
const locales = [{ value: 'ru', label: 'RU' }, { value: 'en', label: 'EN' }] as const
const words = {
  ru: {
    title: 'Страница подписки', intro: 'Что видит человек, открывший ссылку',
    appearance: 'Вид страницы', name: 'Название', locale: 'Язык по умолчанию',
    automatic: 'По настройке панели', localeHint: 'RU/EN на самой странице и язык браузера имеют приоритет над выбранным здесь языком.',
    refusal: 'Когда подключиться нельзя', refusalHint: 'Пустое поле использует стандартный текст.',
    textLanguage: 'Язык текста', previewLanguage: 'Язык предпросмотра',
    applications: 'Приложения на странице', applicationsHint: 'Показываются только выбранные приложения, подходящие устройству и подписке. Ссылка для ручной настройки доступна всегда.',
    standardApps: 'Использовать каталог по умолчанию', router: 'Роутер',
    preview: 'Предпросмотр', open: 'Открыть в новой вкладке',
    previewHint: 'Временная ссылка с вымышленными данными и текущим черновиком. Действует 15 минут.',
    previewError: 'Предпросмотр не открылся', previewErrorBody: 'Ссылка предпросмотра недоступна. Настройки по-прежнему можно сохранить.',
    settingsError: 'Не удалось загрузить настройки страницы', retry: 'Повторить', loading: 'Загрузка…',
    dirty: 'не сохранено', cancel: 'Отмена', save: 'Сохранить', saved: 'Сохранено',
    dead: { expired: 'Срок закончился', limited: 'Лимит исчерпан', disabled: 'Доступ отключён' },
    state: { active: 'активна', expiring: 'истекает', expired: 'истекла', limited: 'лимит исчерпан', disabled: 'отключена' },
  },
  en: {
    title: 'Subscription page', intro: 'What a visitor sees when opening the link',
    appearance: 'Page appearance', name: 'Title', locale: 'Default language',
    automatic: 'Use panel settings', localeHint: 'The language selected on the page and the browser language take precedence over this setting.',
    refusal: 'When access is unavailable', refusalHint: 'An empty field uses the standard text.',
    textLanguage: 'Text language', previewLanguage: 'Preview language',
    applications: 'Apps on the page', applicationsHint: 'Only selected apps compatible with the device and subscription appear. The manual setup link is always available.',
    standardApps: 'Use the default catalog', router: 'Router',
    preview: 'Preview', open: 'Open in a new tab',
    previewHint: 'A temporary link with synthetic data and the current draft. Valid for 15 minutes.',
    previewError: 'Preview did not open', previewErrorBody: 'The preview link is unavailable. You can still save the settings.',
    settingsError: 'Could not load page settings', retry: 'Retry', loading: 'Loading…',
    dirty: 'unsaved', cancel: 'Cancel', save: 'Save', saved: 'Saved',
    dead: { expired: 'Subscription expired', limited: 'Traffic limit reached', disabled: 'Access disabled' },
    state: { active: 'active', expiring: 'expiring', expired: 'expired', limited: 'limit reached', disabled: 'disabled' },
  },
}

function readDraft(settings: AdminSettings) {
  return {
    subscriptionProfileTitle: settings.subscriptionProfileTitle ?? null,
    subscriptionPageLocale: settings.subscriptionPageLocale ?? null,
    subscriptionPageApps: settings.subscriptionPageApps ?? null,
    subscriptionDeadTexts: settings.subscriptionDeadTexts ?? null,
  }
}
type Draft = ReturnType<typeof readDraft>

function Preview({ draft, initialLang }: { draft: Draft; initialLang: Locale }) {
  const w = useDict(words)
  const [lang, setLang] = useState(initialLang)
  const [state, setState] = useState<PreviewState>('active')
  const [debounced, setDebounced] = useState(draft)
  const [broken, setBroken] = useState<string | null>(null)

  useEffect(() => {
    const timer = setTimeout(() => setDebounced(draft), 350)
    return () => clearTimeout(timer)
  }, [draft])

  const query = useQuery({
    queryKey: ['subscription-page-preview', state, lang, debounced],
    queryFn: async () => (await api.post<{ url?: string; expiresInSeconds?: number }>(
      '/api/settings/subscription/preview-url', { state, lang, draft: { ...debounced, subscriptionProfileTitle: debounced.subscriptionProfileTitle?.trim() || null } },
    )).data,
    retry: false,
    staleTime: 14 * 60_000,
    refetchInterval: 14 * 60_000,
  })
  const path = query.data?.url ? previewPath(query.data.url) : ''
  const valid = /^\/api\/settings\/subscription\/preview\/[0-9a-f-]{36}(?:\?|$)/i.test(path)
  const waiting = query.isPending || draft !== debounced
  const failed = query.isError || !valid || broken === path
  const ready = !waiting && !failed
  return <section className={styles.card}>
    <div className={styles.line}>
      <h2>{w.preview}</h2>
      <Segmented label={w.previewLanguage} options={locales} value={lang} onChange={setLang} />
    </div>
    <div className={styles.chips}>{states.map(item =>
      <Chip key={item} label={w.state[item]} active={state === item} onClick={() => setState(item)} />)}</div>
    <div className={styles.frame}>
      {waiting ? <QueryLoading label={w.loading} /> : failed ?
        <QueryFailed title={w.previewError} body={w.previewErrorBody} retryLabel={w.retry}
          onRetry={() => { setBroken(null); void query.refetch() }} /> :
        <iframe key={path} title={w.preview} src={path} onLoad={event => {
          const document = event.currentTarget.contentDocument
          if (document && document.contentType !== 'text/html') setBroken(path)
        }} />}
    </div>
    <p className={styles.note}>{w.previewHint}</p>
    {ready ? <a className={styles.open} href={path} target="_blank" rel="noopener noreferrer">{w.open}</a> :
      <Button disabled>{w.open}</Button>}
  </section>
}

function Editor({ settings }: { settings: AdminSettings }) {
  const w = useDict(words)
  const { locale } = useLocale()
  const save = useSaveSettings()
  const toast = useToast()
  const [saved, setSaved] = useState(() => readDraft(settings))
  const [draft, setDraft] = useState(saved)
  const [textLocale, setTextLocale] = useState<Locale>(locale)
  const [failure, setFailure] = useState<string | null>(null)
  const dirty = JSON.stringify(draft) !== JSON.stringify(saved)
  const guard = useDraftLeave(dirty || save.isPending, save.isPending)
  const options = settings.subscriptionPageAppOptions ?? []
  const selected = draft.subscriptionPageApps ?? options.map(app => app.id)

  function patch(next: Partial<Draft>) {
    setFailure(null)
    setDraft(previous => ({ ...previous, ...next }))
  }
  function setApp(id: ClientId, on: boolean) {
    const next = new Set(selected)
    if (on) next.add(id)
    else next.delete(id)
    patch({ subscriptionPageApps: options.map(app => app.id).filter(item => next.has(item)) })
  }
  function setText(state: typeof deadStates[number], value: string) {
    const text: DeadTexts = { ...draft.subscriptionDeadTexts }
    text[state] = { ...text[state], [textLocale]: value }
    patch({ subscriptionDeadTexts: text })
  }
  function send() {
    if (!dirty || save.isPending) return
    const clean = { ...draft, subscriptionProfileTitle: draft.subscriptionProfileTitle?.trim() || null }

    const changes = Object.fromEntries(Object.entries(clean).filter(([key, value]) =>
      JSON.stringify(value) !== JSON.stringify(saved[key as keyof Draft])))
    save.mutate(changes, {
      onSuccess: () => {
        setSaved(clean)
        setDraft(clean)
        setFailure(null)
        toast.show(w.saved)
      },
      onError: error => setFailure(failureText(error, locale)),
    })
  }

  return <>
    {guard}
    <div className={styles.line}>
      <div><h1>{w.title}</h1><p className={styles.note}>{w.intro}</p></div>
      <div className={styles.actions}>
        {dirty && <span role="status" className={styles.unsaved}>{w.dirty}</span>}
        <Button disabled={!dirty || save.isPending} onClick={() => { setDraft(saved); setFailure(null) }}>{w.cancel}</Button>
        <Button variant="primary" disabled={!dirty || save.isPending} onClick={send}>{w.save}</Button>
      </div>
    </div>
    {failure && <QueryFailedLine retryLabel={w.retry} onRetry={send}>{failure}</QueryFailedLine>}
    <div className={styles.columns}>
      <fieldset className={styles.fields} disabled={save.isPending}>
        <section className={styles.card}>
          <h2>{w.appearance}</h2>
          <div className={styles.appearance}>
            <Field label={w.name}>{props => <Input {...props} maxLength={128}
              value={draft.subscriptionProfileTitle ?? ''} placeholder={settings.brandName ?? 'Iceslab'}
              onChange={event => patch({ subscriptionProfileTitle: event.target.value || null })} />}</Field>
            <Field label={w.locale}>{props => <Select {...props} value={draft.subscriptionPageLocale ?? ''}
              options={[{ value: '', label: w.automatic }, { value: 'ru', label: 'Русский' }, { value: 'en', label: 'English' }]}
              onChange={event => patch({ subscriptionPageLocale: event.target.value === 'en' ? 'en' : event.target.value === 'ru' ? 'ru' : null })} />}</Field>
          </div>
          <p className={styles.note}>{w.localeHint}</p>
        </section>
        <section className={styles.card}>
          <div className={styles.line}><h2>{w.refusal}</h2>
            <Segmented label={w.textLanguage} options={locales} value={textLocale} onChange={setTextLocale} /></div>
          <p className={styles.note}>{w.refusalHint}</p>
          {deadStates.map(state => <Field key={state} label={w.dead[state]}>{props => <textarea {...props}
            rows={2} maxLength={400} value={draft.subscriptionDeadTexts?.[state]?.[textLocale] ?? ''}
            onChange={event => setText(state, event.target.value)} />}</Field>)}
        </section>
        <section className={styles.card}>
          <h2>{w.applications}</h2>
          <p className={styles.note}>{w.applicationsHint}</p>
          <div className={styles.apps}>{options.map(app => <label key={app.id}>
            <input type="checkbox" checked={selected.includes(app.id)} onChange={event => setApp(app.id, event.target.checked)} />
            <span>{app.name}</span><small>{app.platforms.map(platform => platform === 'router' ? w.router : platformNames[platform]).join(', ')}</small>
          </label>)}</div>
          <Button disabled={draft.subscriptionPageApps === null} onClick={() => patch({ subscriptionPageApps: null })}>{w.standardApps}</Button>
        </section>
      </fieldset>
      <Preview draft={draft} initialLang={saved.subscriptionPageLocale ?? locale} />
    </div>
  </>
}

export default function SubscriptionPageEditor() {
  const w = useDict(words)
  const { locale } = useLocale()
  const settings = useSettings()
  if (settings.isError && !settings.data) return <QueryFailed title={w.settingsError}
    body={failureText(settings.error, locale)} retryLabel={w.retry} onRetry={() => void settings.refetch()} />
  if (!settings.data) return <QueryLoading label={w.loading} />
  return <>
    {settings.isError && <QueryFailedLine retryLabel={w.retry} onRetry={() => void settings.refetch()}>
      {failureText(settings.error, locale)}
    </QueryFailedLine>}
    <Editor settings={settings.data} />
  </>
}
