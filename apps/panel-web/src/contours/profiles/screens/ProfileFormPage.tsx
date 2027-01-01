import { useOpenSteps } from '@/ui/Step/useOpenSteps'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { Link, useNavigate, useParams, useSearchParams } from 'react-router-dom'
import styles from '@/contours/profiles/components/profiles.module.css'
import { useProtocolSteps, type StepDef } from '@/contours/profiles/components/ProtocolSteps'
import { RecipeRail } from '@/contours/profiles/components/RecipeRail'
import { DICT } from '@/contours/profiles/dict'
import { useAllBindings, useAllHosts, useCreateProfile, useDeleteProfile, useDestCheck, useFleetNames, useFormats, useKeypair, useProfilesList, useUpdateProfile } from '@/contours/profiles/hooks/useProfiles'
import { generateStep, useGenerateGate } from '@/contours/profiles/lib/generateImpact'
import { handshakeRecordFacts } from '@/contours/profiles/lib/handshakeRecord'
import { createBody, formProblems, updateBody } from '@/contours/profiles/lib/profileBody'
import { defaults } from '@/contours/profiles/lib/profileDefaults'
import type { FormValues } from '@/contours/profiles/lib/profileFormValues'
import { isPlainSubprotocol } from '@/contours/profiles/lib/plainSubprotocol'
import { profileConfigOf } from '@/contours/profiles/lib/profileConfig'
import { ENGINE_CHOICE_PROTOCOLS, profileEngineLabel, profileKindKey } from '@/contours/profiles/lib/profileKinds'
import { randomShortIds, recipeApplyPlan, type Recipe } from '@/contours/profiles/lib/recipes'
import { SOCKOPT_FIELDS } from '@/contours/profiles/lib/xraySockopt'
import { singboxXrayPatch } from '@/contours/profiles/lib/xrayTransports'
import { DICT as RECIPE_DICT } from '@/contours/profiles/recipesDict'
import { RadioRow } from '@/ui/RadioRow/RadioRow'
import { settleXrayFields, xrayFieldReactions } from '@/contours/profiles/lib/xrayFieldReactions'
import { lastHostCheck, useSquads } from '@/lib/domain/squads'
import { fmtNumber } from '@/lib/format'
import { inboundWords } from '@/contours/profiles/console/inboundWords'
import { useDict, useLocale } from '@/lib/i18n'
import { guardedLeave, useLeaveGuard } from '@/lib/leaveGuard'
import { failureText } from '@/lib/net/messages'
import { hostSelectionRequired } from '@/lib/net/removalRefusal'
import type { Profile, ProfileConsoleExamples, ProfileKeyImpact, RevisionSource, TestConnectResult } from '@/lib/old/profiles'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Field, Input } from '@/ui/Field/Field'
import { Flag } from '@/ui/Flag/Flag'
import { Icon } from '@/ui/Icon/Icon'
import { QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'
import { hysteriaFile, isNativeHysteria, printHysteria, readHysteria } from '@/contours/profiles/console/hysteriaYaml'
import { useRevisionConsole } from '@/contours/profiles/console/useRevisionConsole'
import { CreateConsole } from '@/contours/profiles/console/CreateConsole'
import { ConsoleIssue, keyPositions } from '@/contours/profiles/console/jsonKeys'
import { consoleError, fromForm, isObject, managedField, printInbound, readInbound, rebase, supportsConsole } from '@/contours/profiles/console/createInbound'
import type { ProfileError } from '@/ui/CodeArea/text'
import { Step } from '@/ui/Step/Step'
import { useToast } from '@/ui/Toast/useToast'

type KeyAsk = { kind: 'confirm'; impact: ProfileKeyImpact } | { kind: 'unknown' } | null

interface Tile {
  key: string
  label: string
  protocol: FormValues['protocol']
  subprotocol?: FormValues['xraySubprotocol']
  /** Fixed by the protocol; absent where the Core step chooses. */
  engine?: FormValues['engine']
}

// Flat tiles (design 05.11): VLESS is `protocol: xray` and `subprotocol: vless`, the core comes second.
const TILES: readonly Tile[] = [
  { key: 'vless', label: 'VLESS', protocol: 'xray', subprotocol: 'vless' },
  { key: 'vmess', label: 'VMess', protocol: 'xray', subprotocol: 'vmess' },
  { key: 'trojan', label: 'Trojan', protocol: 'xray', subprotocol: 'trojan' },
  { key: 'hysteria', label: 'Hysteria 2', protocol: 'hysteria' },
  { key: 'amneziawg', label: 'AmneziaWG', protocol: 'amneziawg', engine: 'native' },
  { key: 'shadowsocks', label: 'Shadowsocks 2022', protocol: 'shadowsocks' },
  { key: 'naive', label: 'NaiveProxy', protocol: 'naive', engine: 'native' },
  { key: 'mieru', label: 'Mieru', protocol: 'mieru', engine: 'native' },
  { key: 'mtproto', label: 'MTProto', protocol: 'mtproto', engine: 'native' },
  { key: 'socks5', label: 'SOCKS5', protocol: 'xray', subprotocol: 'socks', engine: 'native' },
  { key: 'http', label: 'HTTP', protocol: 'xray', subprotocol: 'http', engine: 'native' },
  { key: 'tuic', label: 'TUIC', protocol: 'tuic', engine: 'native' },
  { key: 'anytls', label: 'AnyTLS', protocol: 'anytls', engine: 'native' },
  { key: 'shadowtls', label: 'ShadowTLS', protocol: 'shadowtls', engine: 'native' },
]

function forTile(tile: Tile, values: FormValues): FormValues {
  const keepXray = values.protocol === 'xray' && tile.protocol === 'xray' &&
    !isPlainSubprotocol(values.xraySubprotocol) && !isPlainSubprotocol(tile.subprotocol)
  const next = settleXrayFields({
    ...(keepXray ? values : defaults(null)),
    name: values.name, description: values.description, enabled: values.enabled,
    protocol: tile.protocol, engine: keepXray && tile.subprotocol !== 'vmess' ? values.engine : tile.engine ?? 'native',
    xraySubprotocol: tile.subprotocol ?? 'vless',
  })
  return { ...next, ...singboxXrayPatch(next) }
}

const tileOf = (values: Pick<FormValues, 'protocol' | 'xraySubprotocol'>) => TILES.find((t) => t.protocol === values.protocol && (t.protocol !== 'xray' || t.subprotocol === values.xraySubprotocol))

function destWords(row: TestConnectResult, words: { destRefused: (why: string) => string; destRecord: (b: number, l: number) => string }) {
  const facts = handshakeRecordFacts(row)
  return words.destRefused(facts?.over ? words.destRecord(facts.bytes, facts.limit) : (row.error ?? '-'))
}

function RightColumn({ profile, values, rail, revisions }: { profile: Profile | null; values: FormValues; rail: ReactNode; revisions: ReactNode }) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const bindings = useAllBindings()
  const hosts = useAllHosts()
  const fleet = useFleetNames()
  const formats = useFormats(profile?.id ?? null)
  const nodes = new Map(fleet.data?.nodes.map(node => [node.id,node]))
  const mine = (bindings.data?.bindings ?? []).filter((b) => b.profileId === profile?.id)
  const myIds = new Set(mine.map((b) => b.id))
  const myHosts = (hosts.data?.hosts ?? []).filter((h) => myIds.has(h.bindingId))
  const leftOut = formats.data?.formats.filter((f) => !f.carried).map((f) => f.format) ?? []
  const formatsUnknown = formats.isError || formats.data === null
  return (
    <aside className={styles.right}>
      {revisions}
      {profile ? (
        <>
          <section className={styles.panel + ' ' + styles.hostSummary}>
            <header><h2 className={styles.panelTitle}>{words.rightHosts}</h2>{hosts.data && bindings.data && !hosts.isError && !bindings.isError && <small>{myHosts.length}</small>}</header>
            {(hosts.isError || bindings.isError) && (
              <QueryFailedLine
                retryLabel={words.retry}
                onRetry={() => {
                  void hosts.refetch()
                  void bindings.refetch()
                }}
              >
                {words.rightHostsFailed}
              </QueryFailedLine>
            )}
            {hosts.data && bindings.data && myHosts.length === 0 && <p className={styles.note}>{words.rightNoHosts}</p>}
            <ul className={styles.hostList}>
              {myHosts.map((host) => {
                const binding = mine.find((b) => b.id === host.bindingId)
                const node = binding && nodes.get(binding.nodeId)
                return (
                  <li key={host.id}>
                    {node?.countryCode && <Flag code={node.countryCode}/>}
                    <Link className={styles.link} to={`/hosts/${host.id}`}>
                      {host.remark}
                    </Link>
                    <span className={styles.muted}>
                      {' '}
                      {binding ? `${node?.name ?? binding.nodeId.slice(0,8)} · ${host.portOverride ?? binding.publicPort ?? binding.port}` : ''}
                    </span>
                  </li>
                )
              })}
            </ul>
            <dl>
              <dt>{words.columns.users}</dt><dd>{fmtNumber(profile.userCount ?? 0, locale)}</dd>
              <dt>{words.willNotGet}</dt><dd>{formatsUnknown ? words.willNotGetUnknown : leftOut.length > 0 ? leftOut.join(', ') : words.willNotGetNone}</dd>
            </dl>
          </section>
          {rail}
        </>
      ) : (
        <>
          {rail}
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.rightGets}</h2>
            <p className={styles.note}>
              {values.protocol}, {profileEngineLabel(values.protocol, values.engine)}
            </p>
            <p className={styles.note}>{words.rightNoHosts}</p>
          </section>
        </>
      )}
    </aside>
  )
}

function ProfileForm({ profile, onDone, reviewConsole, examples, reload }: { reviewConsole: boolean; examples?: ProfileConsoleExamples; profile: Profile | null; onDone: (saved: Profile) => void; reload?: () => Promise<Profile> }) {
  const words = useDict(DICT)
  const recipeWords = useDict(RECIPE_DICT)
  const { locale } = useLocale()
  const toast = useToast()
  const navigate = useNavigate()
  const [search] = useSearchParams()
  const completedWrite = useRef(false)
  const [leave, setLeave] = useState<{ go: () => void } | null>(null)
  const isEdit = profile !== null
  const [initial, setInitial] = useState<FormValues>(() => {
    const base = defaults(profile)
    const selected = !profile && TILES.find(tile => tile.key === search.get('type'))
    return selected ? forTile(selected, base) : settleXrayFields(base)
  })
  const [values, setValues] = useState<FormValues>(initial)
  const valuesRef = useRef(values)
  useEffect(() => { valuesRef.current = values }, [values])
  const hysteria = isNativeHysteria(values)
  const canConsole = hysteria || supportsConsole(values)
  const tile = tileOf(values)
  const exampleKey = (tile?.key ?? '') + (values.engine === 'singbox' ? '/singbox' : '')
  const example = !hysteria && reviewConsole ? examples?.[exampleKey] : undefined
  const storedDocument = reviewConsole && profile && 'reviewDocument' in profile ? profile.reviewDocument : null
  const exampleInitial = isObject(storedDocument) && storedDocument.key === exampleKey && typeof storedDocument.text === 'string' ? storedDocument.text : example?.text
  const [exampleDrafts, setExampleDrafts] = useState<Record<string, string>>({})
  const [exampleOpen, setExampleOpen] = useState(false)
  const exampleText = exampleDrafts[exampleKey] ?? exampleInitial ?? ''
  const storedInbound = reviewConsole && profile && 'reviewInbound' in profile ? profile.reviewInbound : null
  const [consoleState, setConsoleState] = useState(() => ({
    base: fromForm(initial), raw: isObject(storedInbound) ? storedInbound : fromForm(initial),
  }))
  const textFor = (next: FormValues) =>
    isNativeHysteria(next) ? printHysteria(next) : supportsConsole(next) ? printInbound(fromForm(next)) : null
  const [draft, setDraft] = useState(() => !isEdit && search.get('mode') === 'console' ? textFor(initial) : null)
  const [editorError, setEditorError] = useState<(ProfileError & { rejectedEdit?: boolean }) | null>(null)
  const [switchTo, setSwitchTo] = useState<Tile | null>(null)
  const currentRaw = () => rebase(consoleState.base, fromForm(values), consoleState.raw)
  const currentText = () => hysteria ? printHysteria(values) : printInbound(currentRaw())
  const unsupported = reviewConsole ? undefined : words.unsupportedConsoleField
  function readDraft() {
    try {
      if (hysteria) {
        const next = draft === null ? values : readHysteria(draft, values, locale)
        setEditorError(null)
        return { values: next, raw: null }
      }
      const parsed = draft === null ? { raw: currentRaw(), values } : readInbound(draft, values, words.duplicateKey, unsupported, inboundWords[locale])
      setEditorError(null)
      return parsed
    } catch (error) {
      setEditorError(consoleError(error, draft ?? '', inboundWords[locale]))
      return null
    }
  }
  // Never rewrite the textarea during typing. Save still parses synchronously.
  useEffect(() => {
    if (draft === null) return
    const timer = window.setTimeout(() => {
      try {
        if (hysteria) readHysteria(draft, values, locale)
        else readInbound(draft, values, words.duplicateKey, unsupported, inboundWords[locale])
      } catch (error) {
        setEditorError(consoleError(error, draft, inboundWords[locale]))
      }
    }, 240)
    return () => window.clearTimeout(timer)
  }, [draft, values, hysteria, locale, words.duplicateKey, unsupported])

  function changeMode(mode: 'form' | 'console') {
    if (example) { setExampleOpen(mode === 'console'); return }
    if (mode === 'console') {
      setDraft(currentText())
      setEditorError(null)
    } else if (draft !== null) {
      // A legacy XHTTP profile may already be invalid. Let the operator return
      // from its unchanged JSON to the form to repair it.
      if (xhttpIssue && draft === currentText()) {
        setEditorError(null)
        setDraft(null)
        return
      }
      const parsed = readDraft()
      if (!parsed) return
      setValues(parsed.values)
      if (parsed.raw) setConsoleState({ base: fromForm(parsed.values), raw: parsed.raw })
      setDraft(null)
    }
  }
  const expansion = useOpenSteps<string>(isEdit ? [] : ['protocol'])
  const stepArea = useRef<HTMLDivElement>(null)
  const [nameVisited, setNameVisited] = useState(false)
  const [refusal, setRefusal] = useState<string | null>(null)
  const [restoreSync, setRestoreSync] = useState<'pending' | 'failed' | null>(null)
  const [destError, setDestError] = useState<string | null>(null)
  const [keyAsk, setKeyAsk] = useState<KeyAsk>(null)
  const [deleting, setDeleting] = useState(false)
  const [removeRefusal, setRemoveRefusal] = useState<string | null>(null)
  const [preparing, setPreparing] = useState(false)
  const submitBusy = useRef(false)
  const keypair = useKeypair()
  const keypairTask = useRef<Promise<{ privateKey: string; publicKey: string }> | null>(null)
  const gate = useGenerateGate(profile?.id ?? null)
  const create = useCreateProfile()
  const update = useUpdateProfile(profile?.id ?? '')
  const remove = useDeleteProfile()
  const check = useDestCheck()
  const bindings = useAllBindings()
  const hosts = useAllHosts()
  const squads = useSquads()

  const patch = (next: Partial<FormValues>) => {
    setValues((previous) => {
      const merged = { ...previous, ...next }
      return { ...merged, ...(xrayFieldReactions(merged, previous) ?? {}) }
    })
    setRefusal(null)
    if ('xrayDest' in next || 'xraySecurity' in next) setDestError(null)
  }

  const trackKeypair = (protocol: 'xray' | 'amneziawg') => {
    const task = keypair.mutateAsync(protocol)
    keypairTask.current = task
    void task.then(
      () => { if (keypairTask.current === task) keypairTask.current = null },
      () => { if (keypairTask.current === task) keypairTask.current = null },
    )
    return task
  }

  const runKeys = () => {
    const protocol = values.protocol === 'amneziawg' ? 'amneziawg' : 'xray'
    void trackKeypair(protocol).then((pair) => {
        patch(protocol === 'amneziawg' ? { awgServerPriv: pair.privateKey, awgServerPub: pair.publicKey } : { xrayPrivateKey: pair.privateKey, xrayPublicKey: pair.publicKey })
        toast.show(words.keysGenerated)
      }).catch((err: unknown) => toast.show(failureText(err, locale), 'failed'))
  }

  /**
   * Only the protocol's own recipe keys are written (recipeApplyPlan), the rest is named. A recipe
   * means a working combo after one click, so missing key material is generated; present keys stay,
   * they are never replaced in passing: that goes through the key window.
   */
  const applyRecipe = (recipe: Recipe) => {
    const { apply, skipped } = recipeApplyPlan(values.protocol, recipe, values)
    patch(apply as Partial<FormValues>)
    if (skipped.length > 0) toast.show(recipeWords.skippedFields(skipped.join(', ')), 'partial')
    const keysFailed = (err: unknown) => toast.show(recipeWords.keysFailed(failureText(err, locale)), 'partial')
    if (recipe.protocol === 'xray' && !isPlainSubprotocol(String(apply.xraySubprotocol ?? values.xraySubprotocol))) {
      if (!values.xrayShortIds.trim()) patch({ xrayShortIds: randomShortIds() })
      if (!values.xrayPrivateKey) void trackKeypair('xray').then((pair) => patch({ xrayPrivateKey: pair.privateKey, xrayPublicKey: pair.publicKey })).catch(keysFailed)
    }
    if (recipe.protocol === 'amneziawg' && !values.awgServerPriv) {
      void trackKeypair('amneziawg').then((pair) => patch({ awgServerPriv: pair.privateKey, awgServerPub: pair.publicKey })).catch(keysFailed)
    }
  }

  // The count is read again before the window (A-225): a cached zero must not let the key change.
  const onGenerate = () =>
    gate.press((fresh) => {
      switch (generateStep(fresh)) {
        case 'run':
          runKeys()
          return
        case 'confirm':
          if (fresh.kind === 'ready') setKeyAsk({ kind: 'confirm', impact: fresh })
          return
        case 'unknown':
          setKeyAsk({ kind: 'unknown' })
          return
        case 'wait':
          return
      }
    })

  const steps: StepDef[] = useProtocolSteps({ values, patch, isEdit, profile, onGenerate, generating: keypair.isPending || gate.checking || gate.impact.kind === 'loading', destError })
  const problems = formProblems(values)
  const body = profile ? updateBody(initial, values, profile) : null
  const manualChange = canConsole && (
    (draft !== null && draft !== currentText()) ||
    !hysteria && JSON.stringify(consoleState.raw) !== JSON.stringify(isObject(storedInbound) ? storedInbound : fromForm(initial))
  )
  const showingExample = Boolean(example && exampleOpen)
  const inConsole = showingExample || draft !== null
  const dirty = Boolean(example && exampleText !== exampleInitial) || manualChange ||
    (profile ? Object.keys(body ?? {}).length > 0 : JSON.stringify(values) !== JSON.stringify(initial))
  const changed = !profile || dirty
  const saving = create.isPending || update.isPending || check.isPending || keypair.isPending || preparing
  async function syncRestoredProfile() {
    if (!reload) return
    setRestoreSync('pending')
    try {
      const fresh = await reload()
      const next = settleXrayFields(defaults(fresh))
      const raw = fromForm(next)
      setInitial(next)
      setValues(next)
      setConsoleState({ base: raw, raw })
      setDraft(previous => previous === null || !(isNativeHysteria(next) || supportsConsole(next)) ? null
        : isNativeHysteria(next) ? printHysteria(next) : printInbound(raw))
      setEditorError(null)
      setRefusal(null)
      setDestError(null)
      setRestoreSync(null)
      toast.show(words.revisionSaved)
    } catch {
      setRestoreSync('failed')
    }
  }
  const revisions = useRevisionConsole(profile?.id, dirty, saving || restoreSync !== null, syncRestoredProfile)
  const writing = saving || revisions.restoring || restoreSync === 'pending'
  const locked = writing || restoreSync === 'failed'
  useLeaveGuard(dirty, (go) => {
    if (completedWrite.current) go()
    else setLeave({ go })
  })
  // XHTTP publication requires exact TCP settings even when editing metadata.
  const xhttpIssue = values.xrayNetwork === 'xhttp' ? SOCKOPT_FIELDS.find(({ field }) => field === problems.tcp) : undefined
  const configTouched = !profile || JSON.stringify(profileConfigOf(values)) !== JSON.stringify(profileConfigOf(initial))
  const blocked = problems.name !== undefined || xhttpIssue !== undefined || (configTouched && Object.keys(problems).length > 0)
  const submitBlocked = inConsole ? Boolean(problems.name || editorError?.rejectedEdit || (draft === null && xhttpIssue)) : blocked
  const kindKey = profileKindKey(values.protocol, values.engine, values.xraySubprotocol)
  const setEngine = (engine: FormValues['engine']) => {
    const next = { ...values, engine }
    setValues({ ...next, ...singboxXrayPatch(next) })
  }
  const hasEngineChoice = !tile?.engine && ENGINE_CHOICE_PROTOCOLS.includes(values.protocol) && !isPlainSubprotocol(values.xraySubprotocol)

  const activeSteps = ['protocol', ...(hasEngineChoice ? ['engine'] : []), ...steps.filter((step) => !step.faded).map((step) => step.id)]
  const advance = (id: string) => {
    const next = activeSteps[activeSteps.indexOf(id) + 1]
    if (isEdit || !next) return null
    return <div className={styles.stepFooter}><Button onClick={() => {
      expansion.reveal(next)
      requestAnimationFrame(() => stepArea.current?.querySelector<HTMLButtonElement>('button[data-step="' + next + '"]')?.focus())
    }}>{words.next}</Button></div>
  }

  const afterSave = async (saved: Profile, submitted = values) => {
    if (!isEdit) completedWrite.current = true
    // E23 by the old request after the save (6.6): a refusal stands at the field.
    if (saved.protocol === 'xray' && submitted.xraySecurity === 'reality' && submitted.xrayRealityMode === 'steal-others') {
      const refused = await check.mutateAsync(saved.id).catch(() => null)
      if (refused === null) {
        toast.show(words.savedDestUnavailable, 'partial')
        onDone(saved)
        return
      }
      const first = refused[0]
      if (first) {
        setDestError(destWords(first, words))
        expansion.reveal('masquerade')
        toast.show(words.savedDestRefused, 'partial')
        if (!isEdit) onDone(saved)
        return
      }
    }
    const tcpChanged = SOCKOPT_FIELDS.some(({ field }) => submitted[field].trim() !== initial[field].trim())
    // XHTTP changes the core's mandatory TCP defaults even when the three inputs
    // are visually empty. Leaving or entering XHTTP therefore also needs the
    // explicit node-sync warning.
    const xhttpTransportChanged = initial.xrayNetwork !== submitted.xrayNetwork && (initial.xrayNetwork === 'xhttp' || submitted.xrayNetwork === 'xhttp')
    if (tcpChanged || xhttpTransportChanged) toast.show(words.savedTcp, 'partial')
    else toast.show(isEdit ? words.saved : words.createdDone(saved.name))
    onDone(saved)
  }

  const submit = () => {
    if (locked || revisions.preview || (draft !== null && editorError?.rejectedEdit) || submitBusy.current) return
    submitBusy.current = true
    void (async () => {
      try {
        const parsed = canConsole ? readDraft() : { raw: null, values }
        if (!parsed) return
        let next = parsed.values
        const pendingKeypair = keypairTask.current
        if (pendingKeypair) {
          setPreparing(true)
          try {
            await pendingKeypair
            await new Promise<void>((resolve) => window.setTimeout(resolve, 0))
            next = valuesRef.current
          } catch (err) {
            setRefusal(`${words.raw.generateFailed}: ${failureText(err, locale)}`)
            return
          } finally {
            setPreparing(false)
          }
        }
        if (problems.name) { setNameVisited(true); return }
        if (draft !== null && Object.keys(formProblems(next)).length) {
          setEditorError({ line: 1, column: 1, reason: words.invalidCombination })
          return
        }
        if (submitBlocked) return
        setRefusal(null)

        // New REALITY profiles need valid key material before the first write. A
        // partial pair is operator input, not permission to replace one half.
        if (!profile && !inConsole && next.protocol === 'xray' && next.xraySecurity === 'reality' && !isPlainSubprotocol(next.xraySubprotocol)) {
          const privateKey = next.xrayPrivateKey.trim()
          const publicKey = next.xrayPublicKey.trim()
          if (Boolean(privateKey) !== Boolean(publicKey)) {
            setRefusal(words.realityPairIncomplete)
            return
          }
          if (!privateKey || !next.xrayShortIds.trim()) {
            setPreparing(true)
            try {
              const shortIds = next.xrayShortIds.trim() || randomShortIds()
              if (!privateKey) {
                const pair = await trackKeypair('xray')
                next = { ...next, xrayPrivateKey: pair.privateKey, xrayPublicKey: pair.publicKey, xrayShortIds: shortIds }
              } else if (!next.xrayShortIds.trim()) {
                next = { ...next, xrayShortIds: shortIds }
              }
            } catch (err) {
              setRefusal(`${words.raw.generateFailed}: ${failureText(err, locale)}`)
              return
            } finally {
              setPreparing(false)
            }
            setValues(next)
          }
        }

        const extra = example && (showingExample || exampleText !== exampleInitial)
          ? { reviewDocument: { key: exampleKey, text: exampleText } }
          : reviewConsole && supportsConsole(values) ? { reviewInbound: parsed.raw }
          : reviewConsole && isObject(storedInbound) ? { reviewInbound: null } : {}
        const revisionSource: RevisionSource = inConsole ? 'console' : 'form'
        const onError = (err: unknown) => setRefusal(failureText(err, locale))
        try {
          if (profile) {
            const saved = await update.mutateAsync({ ...updateBody(initial, next, profile), ...extra, revisionSource })
            const savedValues = { ...next, description: saved.description ?? '' }
            setInitial(savedValues)
            setValues(savedValues)
            if (hysteria && draft !== null) setDraft(printHysteria(next))
            if (parsed.raw) {
              setConsoleState({ base: fromForm(next), raw: parsed.raw })
              if (draft !== null) setDraft(printInbound(parsed.raw))
            }
            await afterSave(saved, next)
          } else {
            const saved = await create.mutateAsync({ ...createBody(next), ...extra, revisionSource })
            await afterSave(saved, next)
          }
        } catch (err) {
          onError(err)
        }
      } finally {
        submitBusy.current = false
      }
    })()
  }

  const opensNew = (target: Tile) => isEdit && (target.protocol !== profile.protocol || isPlainSubprotocol(target.subprotocol))
  const switchProtocol = (target: Tile) => {
    let transferable = values
    if (draft !== null && supportsConsole(values) && target.protocol === 'xray') {
      try { transferable = readInbound(draft, values, words.duplicateKey, undefined, inboundWords[locale]).values } catch { /* Keep the last valid form values. */ }
    }
    const fresh = forTile(target, transferable)
    const raw = fromForm(fresh)
    const text = inConsole ? textFor(fresh) : null
    setValues(fresh)
    setConsoleState({ base: raw, raw })
    setExampleOpen(inConsole && text === null)
    setDraft(text)
    expansion.reveal('protocol')
    setEditorError(null)
    setRefusal(null)
    setDestError(null)
    setSwitchTo(null)
  }
  const pickTile = (target: Tile) => {
    if (target.key === tile?.key || revisions.preview) return
    if (opensNew(target)) {
      guardedLeave(() => void navigate('/profiles/new?type=' + target.key + '&mode=console'))
    } else if (
      (draft !== null && draft !== currentText()) ||
      JSON.stringify(consoleState.raw) !== JSON.stringify(consoleState.base) ||
      exampleText !== (exampleInitial ?? '')
    ) {
      setSwitchTo(target)
    } else switchProtocol(target)
  }
  const chooseInConsole = (label: string) => {
    const target = TILES.find(item => item.label === label)
    if (target) pickTile(target)
  }

  const updateInConsole = (next: FormValues, raw: ReturnType<typeof fromForm>) => {
    setValues(next)
    setConsoleState({ base: fromForm(next), raw })
    setDraft(printInbound(raw))
    setEditorError(null)
  }
  const suggestSecurity = (security: FormValues['xraySecurity']) => {
    if (draft === null) return
    // The value under the cursor may still be incomplete. Repair only that token before parsing.
    const normalized = draft.replace(/("security"\s*:\s*)"[^"\n]*"/, (_, prefix: string) => prefix + JSON.stringify(values.xraySecurity))
    try {
      const parsed = readInbound(normalized, values, words.duplicateKey, undefined, inboundWords[locale])
      const next = { ...parsed.values, xraySecurity: security }
      updateInConsole(next, rebase(fromForm(parsed.values), fromForm(next), parsed.raw))
    } catch (err) { setEditorError(consoleError(err, draft, inboundWords[locale])) }
  }
  const generateInConsole = async () => {
    if (isEdit || hysteria || draft === null) return
    const parsed = readDraft()
    if (!parsed?.raw) return
    const pair = await trackKeypair('xray')
    const next = { ...parsed.values, xrayPrivateKey: pair.privateKey, xrayPublicKey: pair.publicKey,
      xrayShortIds: parsed.values.xrayShortIds || randomShortIds() }
    updateInConsole(next, rebase(fromForm(parsed.values), fromForm(next), parsed.raw))
  }
  const editText = (text: string) => {
    if (hysteria) { setDraft(text); setEditorError(null); setRefusal(null); return }
    try {
      const proposed: unknown = JSON.parse(text)
      const field = isObject(proposed) && managedField(proposed)
      if (field) {
        // This edit is refused, so locate the row in the text that stays visible.
        const visible = draft ?? ''
        let offset = 0
        try { offset = keyPositions(visible, words.duplicateKey).get(field) ?? 0 }
        catch { /* A previous unfinished draft may not have a unique key. */ }
        const error = consoleError(new ConsoleIssue(words.managedFields, offset), visible, inboundWords[locale])
        setEditorError({ ...error, rejectedEdit: true })
        return
      }
    } catch { /* Keep incomplete text while the operator types. */ }
    setDraft(text)
    setEditorError(null)
    setRefusal(null)
  }

  const enabledField = (
    <label className={styles.checkRow}>
    <input type="checkbox" checked={values.enabled} onChange={(e) => patch({ enabled: e.target.checked })} />
    {words.enabled}
    </label>
  )

  const formActions = (
    <>
      <Button size={isEdit ? 'sm' : 'md'} onClick={() => guardedLeave(() => void navigate('/profiles'))}>{words.cancel}</Button>
      <Button size={isEdit ? 'sm' : 'md'} icon={isEdit ? undefined : <Icon name="plus" />} variant="primary" disabled={locked || !!revisions.preview || !changed || submitBlocked} loading={saving} onClick={submit}>
        {isEdit ? words.save : words.create}
      </Button>
    </>
  )

  const impact = keyAsk?.kind === 'confirm' ? keyAsk.impact : null
  // F-32: hosts reach the profile through its bindings, so all three lists must be in before anyone can say "nobody loses".
  const myBindings = bindings.data ? new Set(bindings.data.bindings.filter((b) => b.profileId === profile?.id).map((b) => b.id)) : undefined
  const myHostIds = myBindings && hosts.data ? hosts.data.hosts.filter((h) => myBindings.has(h.bindingId)).map((h) => h.id) : undefined
  const lastOf = lastHostCheck(myHostIds, squads.data)
  const deleteLock = lastOf === null ? words.deleteSquadsUnknown : lastOf.length > 0 ? words.deleteLastHost(lastOf.join(', ')) : null
  return (
    <div className={isEdit ? styles.page + ' ' + styles.profileForm + (inConsole ? ' '+styles.editConsole : '') : styles.creation} onKeyDown={(event) => {
      if (inConsole && !event.nativeEvent.isComposing && (event.ctrlKey || event.metaKey) && (event.code === 'KeyS' || event.key.toLowerCase() === 's')) {
        event.preventDefault()
        if (changed && !event.repeat) submit()
      }
    }}>
      <header className={styles.formHeader}>
        {(!isEdit || inConsole) && <Link className={styles.backButton} to="/profiles" aria-label={words.backToList} onClick={(event) => {
          if (event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
          event.preventDefault()
          guardedLeave(() => void navigate('/profiles'))
        }}><Icon name="chevronLeft" /></Link>}
        <h1 className={styles.pageTitle}>{profile ? profile.name : words.newProfile}</h1>
        {(!isEdit || inConsole) && <div className={styles.actions}>{formActions}</div>}
      </header>
      {refusal && <Banner tone="danger">{refusal}</Banner>}
      {xhttpIssue && draft === null && !expansion.isOpen('advanced') && (
        <Banner tone="danger" action={<Button onClick={() => expansion.reveal('advanced')}>{words.tcpXhttpOpen}</Button>}>
          {words.tcpXhttpError(xhttpIssue.key, xhttpIssue.xhttp, words.unit[xhttpIssue.unit])}
        </Banner>
      )}
      {restoreSync === 'failed' && <QueryFailedLine retryLabel={words.retry} onRetry={() => void syncRestoredProfile()}>{words.revisionReloadFailed}</QueryFailedLine>}
      <div className={styles.columns} inert={locked}>
        <div className={styles.left}>
          <section className={isEdit ? styles.panel : styles.basics}>
            <h2 className={styles.panelTitle}>{words.stepName}</h2>
            <div className={styles.twoFields}>
              <Field label={words.name} requiredValue={isEdit ? undefined : values.name} error={nameVisited && problems.name === 'required' ? words.nameRequired : problems.name === 'latin' ? words.nameLatin : undefined}>
                {(a11y) => <Input {...a11y} placeholder={words.namePlaceholder} onBlur={() => setNameVisited(true)} value={values.name} onChange={(e) => patch({ name: e.target.value })} />}
              </Field>
              <Field label={words.description}>{(a11y) => <Input {...a11y} placeholder={words.descriptionPlaceholder} value={values.description} onChange={(e) => patch({ description: e.target.value })} />}</Field>
            </div>
            {isEdit && enabledField}
          </section>
          <div ref={stepArea} className={isEdit && !inConsole ? styles.left : styles.wizard}>
          {(!isEdit || canConsole || example || revisions.button) && <header className={styles.wizardHeading}>
            <div>
              <h2 className={styles.panelTitle}>{words.protocolSettings}</h2>
              <p className={styles.note}>{!inConsole ? words.stepGuide : words.consoleGuide}</p>
            </div>
            <div className={styles.wizardControls}>
              {(canConsole || example) && <Segmented<'form' | 'console'> label={words.protocolSettings} value={inConsole ? 'console' : 'form'} onChange={(mode) => { revisions.clear(); changeMode(mode) }} options={[{ value: 'form', label: words.formMode }, { value: 'console', label: words.consoleMode }]} />}
              {!inConsole && revisions.button}
            </div>
          </header>}
          {(canConsole && draft !== null) || showingExample ? (
            <CreateConsole key={hysteria ? hysteriaFile.file : example?.file ?? 'inbound'} text={showingExample ? exampleText : draft ?? ''} original={showingExample ? exampleInitial ?? '' : currentText()} error={showingExample ? null : editorError} session={{ isEdit, historyButton: revisions.button, revision: revisions.preview }} protocol={{ label: tile?.label ?? values.protocol, file: hysteria ? hysteriaFile : showingExample ? example : undefined, preview: showingExample }}
              choices={[...TILES.filter((one) => !['mtproto','socks5','http'].includes(one.key)), ...TILES.filter((one) => ['mtproto','socks5','http'].includes(one.key))].map((one) => ({
                label: one.label, engine: ['vless','trojan'].includes(one.key) ? 'xray, sing-box' : one.key === 'vmess' ? 'xray' : one.key === 'hysteria' ? 'hysteria' : words.formMode,
                newDraft: one.key !== tile?.key && opensNew(one),
              })).concat([{ label: 'WEB', engine: words.webUnavailable, newDraft: false }])}
              actions={{ onProtocol: chooseInConsole, onEdit: showingExample ? (text) => setExampleDrafts(previous => ({ ...previous, [exampleKey]: text })) : editText, onSecurity: suggestSecurity, onGenerate: generateInConsole }} />
          ) : revisions.preview ? <section className={styles.panel}>
            {revisions.preview.body}
            <div className={styles.actions}>{revisions.preview.footer}</div>
          </section> : <>
          <Step stepId="protocol" title={words.stepProtocol} open={expansion.isOpen('protocol')} onToggle={() => expansion.toggle('protocol')} value={tile?.label ?? values.protocol}>
            {!isEdit ? (
              <div className={styles.tiles} role="radiogroup" aria-label={words.stepProtocol}>
                {TILES.map((one) => (
                  <button key={one.key} type="button" role="radio" aria-checked={one.key === tile?.key} className={`${styles.tile} ${one.key === tile?.key ? styles.tileOn : ''}`} onClick={() => pickTile(one)}>
                    {one.label}
                  </button>
                ))}
              </div>
            ) : values.protocol === 'xray' && !isPlainSubprotocol(values.xraySubprotocol) ? (
              TILES.filter((one) => one.protocol === 'xray' && !isPlainSubprotocol(one.subprotocol)).map((one) => (
                <RadioRow key={one.key} name="subprotocol" title={one.label} checked={values.xraySubprotocol === one.subprotocol} closedReason={one.subprotocol === 'vmess' && values.engine === 'singbox' ? words.onlyXrayCore : undefined} onSelect={() => one.subprotocol && patch({ xraySubprotocol: one.subprotocol })} />
              ))
            ) : (
              <p className={styles.note}>{tile?.label ?? values.protocol}</p>
            )}
            {advance('protocol')}
          </Step>
          {hasEngineChoice && (
            <Step stepId="engine" title={words.stepEngine} open={expansion.isOpen('engine')} onToggle={() => expansion.toggle('engine')} value={profileEngineLabel(values.protocol, values.engine)}>
              <RadioRow name="engine" title={profileEngineLabel(values.protocol, 'native')} checked={values.engine === 'native'} onSelect={() => setEngine('native')} />
              <RadioRow name="engine" title={profileEngineLabel(values.protocol, 'singbox')} description={values.protocol === 'xray' ? words.singboxOnlyReality : undefined} checked={values.engine === 'singbox'} closedReason={values.xraySubprotocol === 'vmess' && values.protocol === 'xray' ? words.onlyVlessTrojan : undefined} onSelect={() => setEngine('singbox')} />
              {values.protocol === 'hysteria' && <RadioRow name="engine" title="xray" checked={false} closedReason={words.hy2XrayUnavailable} onSelect={() => undefined} />}
              {advance('engine')}
            </Step>
          )}
          {steps.map((step) =>
            step.faded ? (
              <section key={step.id} className={styles.fadedStep}>
                <span>{step.title}</span>
                <span>{step.faded}</span>
              </section>
            ) : (
              <Step key={step.id} stepId={step.id} title={step.title} optional={step.optional} value={step.invalid ? <span className={styles.danger}><Icon name="warn" size="sm" /></span> : step.value} open={expansion.isOpen(step.id)} onToggle={() => expansion.toggle(step.id)}>
                {step.body}
                {advance(step.id)}
              </Step>
            ),
          )}
          </>}
          </div>
          {!isEdit && enabledField}
          {isEdit && <div className={styles.actions}>
            {profile && (
              <Button variant="danger" disabled={deleteLock !== null} title={deleteLock ?? undefined} onClick={() => setDeleting(true)}>
                {words.delete}
              </Button>
            )}
            {profile && deleteLock && <span className={styles.lastHost}>{deleteLock}</span>}
            <span className={styles.spacer} />
            {!inConsole && formActions}
          </div>}
        </div>
        <RightColumn
          profile={profile}
          values={values}
          revisions={revisions.rail}
          rail={
            <RecipeRail
              key={`${kindKey}:${values.xraySubprotocol}`}
              kind={{ kindKey, subprotocol: values.xraySubprotocol, protocol: values.protocol, label: tile?.label ?? values.protocol }}
              profileId={profile?.id ?? null}
              values={{ ...values }}
              onApply={(recipe) => {
                if (draft !== null) {
                  const parsed = readDraft()
                  if (!parsed) return
                  setValues(parsed.values)
                  if (parsed.raw) setConsoleState({ base: fromForm(parsed.values), raw: parsed.raw })
                  setDraft(null)
                }
                setExampleOpen(false)
                applyRecipe(recipe)
              }}
              startOpen={!isEdit && search.get('from') === 'recipe'}
            />
          }
        />
      </div>
      {revisions.dialog}
      {leave && (
        <Confirm title={words.leaveTitle} tone="warn" labels={{ confirm: words.leaveAction, cancel: words.leaveStay }}
          state={{ busy: writing }} onClose={() => setLeave(null)} onConfirm={() => { setLeave(null); leave.go() }}>
          {words.leaveBody}
        </Confirm>
      )}
      {switchTo && <Confirm title={words.rebuildTitle} labels={{ confirm: words.rebuild, cancel: words.cancel }} onClose={() => setSwitchTo(null)} onConfirm={() => switchProtocol(switchTo)}>
        {words.rebuildBody}
      </Confirm>}
      {keyAsk && (
        <Confirm
          title={words.keyWindowTitle}
          labels={{ confirm: words.keyWindowAction, cancel: words.cancel }}
          onClose={() => setKeyAsk(null)}
          onConfirm={() => {
            setKeyAsk(null)
            runKeys()
          }}
        >
          {impact ? words.keyWindowBody(words.keyHosts(impact.hosts), words.keyNodes(impact.nodes), words.keyConfigs(impact.configs)) : words.keyWindowUnknown}
        </Confirm>
      )}
      {deleting && profile && (
        <Confirm
          title={words.deleteTitle(profile.name)}
          labels={{ confirm: words.delete, cancel: words.cancel }}
          state={{ busy: remove.isPending, error: removeRefusal ?? (remove.error ? failureText(remove.error, locale) : null) }}
          onClose={() => { if (!remove.isPending) { setRemoveRefusal(null); setDeleting(false) } }}
          onConfirm={() => {
            setRemoveRefusal(null)
            remove.mutate(profile.id, {
              onSuccess: () => {
                toast.show(words.deleted(profile.name))
                void navigate('/profiles')
              },
              onError: (err) => {
                const affected = hostSelectionRequired(err)
                if (affected) {
                  const labels = affected.map((id) => squads.data?.find((squad) => squad.id === id)?.name ?? id).join(', ')
                  setRemoveRefusal(words.deleteLastHost(labels))
                }
              },
            })
          }}
        >
          {(profile.bindingCount ?? 0) > 0 ? words.deleteWithHosts(profile.bindingCount ?? 0) : words.deleteSafe}
        </Confirm>
      )}
    </div>
  )
}

export default function ProfileFormPage() {
  const { id } = useParams()
  const words = useDict(DICT)
  const { locale } = useLocale()
  const navigate = useNavigate()
  const list = useProfilesList()
  const reviewConsole = list.data?.reviewConsole === true
  if (!id) return <ProfileForm reviewConsole={reviewConsole} examples={list.data?.reviewExamples} profile={null} onDone={(saved) => void navigate(`/profiles/${saved.id}`, { replace: true })} />
  if (list.isPending) return <QueryLoading label={words.loading} />
  if (list.isError && !list.data) return <QueryFailed title={words.failedTitle} body={failureText(list.error, locale)} retryLabel={words.retry} onRetry={() => void list.refetch()} />
  const profile = list.data?.profiles.find((p) => p.id === id)
  if (!profile) return <QueryFailed title={words.goneTitle} body={words.goneBody} retryLabel={words.backToList} onRetry={() => void navigate('/profiles')} />
  return <ProfileForm reviewConsole={reviewConsole} examples={list.data?.reviewExamples} key={profile.id} profile={profile} onDone={() => undefined} reload={async () => {
    const fresh = (await list.refetch({ throwOnError: true })).data?.profiles.find(item => item.id === profile.id)
    if (!fresh) throw new Error(words.goneTitle)
    return fresh
  }} />
}
