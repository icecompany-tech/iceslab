import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { request } from '@/lib/net/client'
import { arr, bool, nullable, num, obj, optional, str } from '@/lib/net/parse'
import { Link, useNavigate, useParams } from 'react-router-dom'
import styles from '@/contours/account/components/account.module.css'
import { DICT } from '@/contours/account/dict'
import { OperationPicker } from '@/contours/account/components/OperationPicker'
import { type ApiToken } from '@/lib/old/settings'
import { isApiError } from '@/lib/net/errors'
import { fmtDateTime } from '@/lib/format'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { Confirm } from '@/ui/Dialog/Confirm'
import { useCreateToken, useRevokeToken } from '@/contours/account/hooks/useAccount'
import { BOT_SCOPES, FULL, RESOURCES, scopesOf, SUB_READ, togglePicked, tokenBody, type TokenSet } from '@/contours/account/lib/tokenBody'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Check } from '@/ui/Check/Check'
import { Command } from '@/ui/Command/Command'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field, Input } from '@/ui/Field/Field'
import { RadioRow } from '@/ui/RadioRow/RadioRow'

const presets = obj({ monitoring: arr(str), editable: optional(bool), operations: optional(arr(obj({id:str,scope:str}))) })
const tokenDto = obj({id:str,name:str,scopes:arr(str),revision:num,operations:nullable(arr(str)),createdAt:str,lastUsedAt:nullable(str)})
function initialSet(token?:ApiToken):TokenSet {
  if (!token) return 'bot'
  if (!token.scopes.length || token.scopes.includes(FULL)) return 'full'
  if (token.scopes.length === 1 && token.scopes[0] === 'monitor:read') return 'monitor'
  if (token.scopes.length === BOT_SCOPES.length && BOT_SCOPES.every(s => token.scopes.includes(s))) return 'bot'
  return 'manual'
}

export default function TokenFormPage() {
  const {id} = useParams()
  const {locale} = useLocale()
  const words = useDict(DICT)
  const token = useQuery({queryKey:['token-edit',id], enabled:Boolean(id), retry:false,
    queryFn:() => request('/api/api-tokens/'+encodeURIComponent(id!),tokenDto)})
  if (!id) return <TokenEditor />
  if (token.isError) return <QueryFailed fullPage title={words.tokensFailed} body={failureText(token.error,locale)} retryLabel={words.retry} onRetry={() => void token.refetch()} />
  if (!token.data) return <QueryLoading label={words.loading} />
  return <TokenEditor key={id} original={token.data} />
}
function TokenEditor({original}:{original?:ApiToken}) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const navigate = useNavigate()
  const create = useCreateToken()
  const revoke = useRevokeToken()
  const [confirmRevoke,setConfirmRevoke] = useState(false)
  const client = useQueryClient()
  const [baseline, setBaseline] = useState(original)
  const [restricted, setRestricted] = useState<readonly string[] | null>(original?.operations ?? null)
  const [conflict,setConflict] = useState(false)
  const ru = locale === 'ru'
  const edit = useMutation({mutationFn: (body:object) => request('/api/api-tokens/'+encodeURIComponent(baseline!.id),tokenDto,{method:'PUT',body})})
  const operations = useQuery({queryKey:['token-operations'], queryFn:() => request('/api/api-tokens/operations', presets), retry:false})
  const [scopeFilter, setScopeFilter] = useState('')
  const [onlySelected, setOnlySelected] = useState(false)
  const [name, setName] = useState(original?.name ?? '')
  // A new token must not inherit a permission set implicitly.  Existing tokens
  // keep their historical permissions when they are opened for a rename/edit.
  const [set, setSet] = useState<TokenSet | null>(original ? initialSet(original) : null)
  const [picked, setPicked] = useState<readonly string[]>(original?.scopes ?? [])
  const [failure, setFailure] = useState<string | null>(null)
  const [issued, setIssued] = useState<string | null>(null)
  const scopes = set ? scopesOf({ set, picked }) : []
  const body = set ? tokenBody({ name, set, picked }) : null
  const catalog = operations.data?.operations
  const enabled = catalog?.filter(op => scopes.includes(FULL) || scopes.includes(op.scope) || (scopes.includes('monitor:read') && operations.data?.monitoring.includes(op.id))).map(op => op.id) ?? []
  const selectedCount = restricted?.length ?? enabled.length
  const preset = (next:TokenSet) => {
    setSet(next)
    if (next !== 'manual') setRestricted(null)
  }
  const setOperations = (next:string[], addedScope?:string) => {
    const draftScopes = [...scopes]
    if (addedScope && !draftScopes.includes(FULL) && !draftScopes.includes(addedScope)) draftScopes.push(addedScope)
    setPicked(draftScopes)
    setSet('manual')
    setRestricted(next)
  }
  const scopeChanged = baseline && !((baseline.scopes.length === 0 && set === 'full') || (baseline.scopes.length === scopes.length && scopes.every(s => baseline.scopes.includes(s))))
  const selectionChanged = baseline && JSON.stringify([...(baseline.operations ?? [])].sort()) !== JSON.stringify([...(restricted ?? [])].sort())
  const changed = baseline && (baseline.name !== name.trim() || scopeChanged || selectionChanged || (baseline.operations === null) !== (restricted === null))
  const refresh = async () => {
    try {
      const updated = await request('/api/api-tokens/'+encodeURIComponent(baseline!.id),tokenDto)
      setBaseline(updated)
      setName(updated.name)
      setSet(initialSet(updated))
      setPicked(updated.scopes)
      setRestricted(updated.operations)
      setConflict(false)
      setFailure(null)
    } catch (err) { setFailure(failureText(err,locale)) }
  }
  const send = () => {
    if (!body || conflict) return
    setFailure(null)
    if (baseline) {
      if (!changed || !operations.data?.editable) return
      edit.mutate({expectedRevision:baseline.revision, ...(scopeChanged && {scopes:body.scopes}),
        ...(baseline.name !== body.name && {name:body.name}),
        ...((selectionChanged || (baseline.operations === null) !== (restricted === null)) && {operations:restricted})}, {
        onSuccess: updated => {
          client.setQueryData(['token-edit',baseline.id],updated)
          void client.invalidateQueries({queryKey:['api-tokens']})
          void navigate('/account')
        },
        onError: err => {
          if (isApiError(err) && err.code === 'TOKEN_REVISION_CONFLICT') setConflict(true)
          setFailure(failureText(err,locale))
        },
      })
      return
    }
    create.mutate({...body,...(restricted && {operations:[...restricted]})}, {
      onSuccess: (token) => setIssued(token.token),
      onError: (err) => setFailure(failureText(err, locale)),
    })
  }
  const tick = (scope: string, label: string) => <Check label={label} checked={picked.includes(scope)} onChange={(on) => setPicked((p) => togglePicked(p, scope, on))} />
  return (
    <div className={styles.page}>
      <div className={styles.toolbar}>
        <div className={styles.actions}>
          <Link className={styles.link} to="/account">
            {words.title}
          </Link>
          <h1 className={styles.pageTitle}>{baseline?.name ?? words.newTitle}</h1>
        </div>
        <div className={styles.actions}>
          {name.trim() === '' && <span className={styles.note}>{words.nameRequired}</span>}
          <Button onClick={() => void navigate('/account')}>{words.cancel}</Button>
          <Button variant="primary" loading={create.isPending || edit.isPending} disabled={!body || conflict || Boolean(baseline && (!changed || !operations.data?.editable))} onClick={send}>
            {baseline ? (ru ? 'Сохранить' : 'Save') : words.issue}
          </Button>
        </div>
      </div>
      {conflict && <Banner tone="warn" action={<Button onClick={() => void refresh()}>{ru ? 'Загрузить сохранённую версию' : 'Load saved version'}</Button>}>{ru ? 'Токен изменил другой оператор. Ваш черновик сохранён на экране.' : 'Another operator changed this token. Your draft is still on screen.'}</Banner>}
      {failure && <Banner tone="danger">{failure}</Banner>}
      <div className={styles.tokenColumns}>
        <div className={styles.left}>
          <section className={styles.panel}>
            <Field label={words.tokenName} requiredValue={baseline ? undefined : name} hint={words.tokenNameHint}>{(a11y) => <Input {...a11y} autoFocus maxLength={64} placeholder={words.tokenNamePlaceholder} value={name} onChange={(e) => setName(e.target.value)} />}</Field>
          </section>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.setTitle}</h2>
            {!set && <p className={styles.amber}>{words.setChoiceRequired}</p>}
            <RadioRow name="set" title={words.setBot} description={words.setBotHint} checked={set === 'bot'} onSelect={() => preset('bot')} />
            {Boolean(operations.data?.monitoring.length) && <RadioRow name="set" title={words.setMonitor} description={words.setMonitorHint} checked={set === 'monitor'} onSelect={() => preset('monitor')} />}
            <RadioRow name="set" title={words.setFull} description={words.setFullHint} checked={set === 'full'} onSelect={() => preset('full')} />
            <RadioRow name="set" title={words.setManual} description={words.setManualHint} checked={set === 'manual'} onSelect={() => { if (set !== 'manual') setPicked(scopes.includes(FULL) ? [...BOT_SCOPES] : scopes); preset('manual') }} />
          </section>
          {catalog && <OperationPicker catalog={catalog} enabled={enabled} selected={restricted} onChange={setOperations} />}
          {set === 'manual' && (!catalog || restricted === null) && (
            <section className={styles.panel}>
              <h2 className={styles.panelTitle}>{words.resourcesTitle}</h2>
              <p className={styles.note}>{words.resourcesHint}</p>
              <Input aria-label={words.findScopes} placeholder={words.findScopes} value={scopeFilter} onChange={e => setScopeFilter(e.target.value)} />
              <label><input type="checkbox" checked={onlySelected} onChange={e => setOnlySelected(e.target.checked)} /> {words.onlySelected}</label>
              <table className={styles.resources} aria-label={words.resourcesTitle}>
                <thead><tr><th scope="col">{words.section}</th><th scope="col">{words.read}</th><th scope="col">{words.write}</th></tr></thead>
                <tbody>
                  {RESOURCES.filter(r => ((words.resource[r] ?? r) + ' ' + r).toLowerCase().includes(scopeFilter.trim().toLowerCase()) && (!onlySelected || picked.includes(r + ':read') || picked.includes(r + ':write'))).map((r) => {
                    const name = words.resource[r] ?? r
                    return (
                      <tr key={r}>
                        <th scope="row">{name}</th>
                        <td>{tick(`${r}:read`, `${name}: ${words.read}`)}</td>
                        <td>{tick(`${r}:write`, `${name}: ${words.write}`)}</td>
                      </tr>
                    )
                  })}
                  {(!onlySelected || picked.includes(SUB_READ)) && (words.subRead + ' ' + SUB_READ).toLowerCase().includes(scopeFilter.trim().toLowerCase()) && <tr>
                    <th scope="row">{words.subRead}</th>
                    <td>{tick(SUB_READ, `${words.subRead}: ${words.read}`)}</td>
                    <td>—</td>
                  </tr>}
                </tbody>
              </table>
            </section>
          )}
        </div>
        <section className={styles.panel}>
          <h2 className={styles.panelTitle}>{words.resultTitle}</h2>
          {scopes.length === 0 && <p className={styles.amber}>{words.resultNone}</p>}
          {scopes.includes(FULL) && restricted === null && <p className={styles.amber}>{words.resultFull}</p>}
          {scopes.length > 0 && !scopes.includes(FULL) && restricted === null && (
            <>
              <p className={styles.note}>{words.resultCount(set === 'monitor' ? operations.data?.monitoring.length ?? 0 : scopes.length)}</p>
              <ul className={styles.plainList}>
                {(set === 'monitor' ? operations.data?.monitoring ?? [] : scopes).map((s) => (
                  <li key={s}>{s}</li>
                ))}
              </ul>
            </>
          )}
          {restricted !== null && <p className={styles.note}>{ru ? 'Только отмеченные операции. Серверные ключи скрыты.' : 'Only the selected operations are allowed. Server keys are hidden.'}</p>}
          {catalog && <p>{ru ? 'Операций' : 'Operations'} · {selectedCount} / {catalog.length}</p>}
          {baseline && <p className={styles.note}>{words.colCreated} · {fmtDateTime(baseline.createdAt,locale)}<br />{words.colLastUsed} · {baseline.lastUsedAt ? fmtDateTime(baseline.lastUsedAt,locale) : words.never}</p>}
          <p className={styles.note}>{operations.data?.editable ? (ru ? 'Изменения прав действуют с последующего запроса. Ключ интеграции сохраняется.' : 'Changes apply to subsequent requests. The integration keeps its key.') : words.resultFixed}</p>
          {baseline && <Button variant="danger" onClick={() => {revoke.reset(); setConfirmRevoke(true)}}>{words.revoke}</Button>}
        </section>
      </div>
      {baseline && confirmRevoke && <Confirm title={words.revokeTitle(baseline.name)} labels={{confirm:words.revoke,cancel:words.cancel}}
        state={{busy:revoke.isPending,error:revoke.isError ? failureText(revoke.error,locale) : null}}
        onConfirm={() => revoke.mutate(baseline.id,{onSuccess:() => void navigate('/account')})}
        onClose={() => {if (!revoke.isPending) setConfirmRevoke(false)}}>
        <p>{words.revokeBody}</p>
      </Confirm>}
      {issued && (
        <Dialog title={words.revealTitle} closeLabel={words.close} onClose={() => void navigate('/account')} footer={<Button variant="primary" onClick={() => void navigate('/account')}>{words.revealDone}</Button>}>
          <p>{words.revealBody}</p>
          <Command text={issued} copyLabel={words.copy} copiedLabel={words.copied} />
        </Dialog>
      )}
    </div>
  )
}
