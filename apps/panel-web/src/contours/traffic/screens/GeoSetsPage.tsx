import { useRef, useState } from 'react'
import { AddUrlWindow, InUseWindow, RolloutWindow, UploadWindow } from '@/contours/traffic/components/GeoWindows'
import styles from '@/contours/traffic/components/traffic.module.css'
import { DICT } from '@/contours/traffic/geoDict'
import { useAllNodes, useDeleteSet, useGeoSetList, useRefreshSet, useReplaceFile } from '@/contours/traffic/hooks/useGeoSets'
import { geoAttention, geoScreenFacts, geoSetActions, geoSetState, uploadProblem } from '@/contours/traffic/lib/geoFacts'
import { useNow } from '@/lib/clock'
import { fmtAge } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { geoSetRefusal, isNotImplemented, nodeGeoFacts, type GeoSet, type GeoUse } from '@/lib/old/geoSets'
import { loadView } from '@/lib/old/loadView'
import { nodeFieldKnown } from '@/lib/old/nodeFields'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Field, Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { Menu, type MenuItem } from '@/ui/Menu/Menu'
import { QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { useToast } from '@/ui/Toast/useToast'

type Adding = 'url' | 'upload' | null

const MS_IN_SECOND = 1000

export default function GeoSetsPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const toast = useToast()
  const now = useNow()
  const list = useGeoSetList()
  const nodes = useAllNodes()
  const refresh = useRefreshSet()
  const replace = useReplaceFile()
  const remove = useDeleteSet()
  const [adding, setAdding] = useState<Adding>(null)
  const [rollingOut, setRollingOut] = useState<GeoSet | null>(null)
  const [deleting, setDeleting] = useState<GeoSet | null>(null)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const [held, setHeld] = useState<readonly GeoUse[] | null>(null)
  const [replacing, setReplacing] = useState<GeoSet | null>(null)
  const [filter, setFilter] = useState<'all' | 'behind' | 'broken'>('all')
  const [search, setSearch] = useState('')
  const file = useRef<HTMLInputElement>(null)
  const unavailable = isNotImplemented(list.error)
  const facts = geoScreenFacts({ ...(list.data ? { sets: list.data.geoSets } : {}), notImplemented: unavailable, failed: list.isError })
  // Counted off the node cards, not the sum of `nodes.behind`: one node behind on two sets is one node.
  const geoKnown = nodeFieldKnown(nodes.data, 'geo')
  const nodesView = loadView(nodes)
  const nodesBehind = nodesView === 'ready' ? (nodes.data?.nodes ?? []).filter((n) => nodeGeoFacts(n, geoKnown)?.state === 'behind').length : nodesView
  const attention = facts.state === 'list' ? geoAttention(facts.sets, nodesBehind) : null
  const sets = facts.state === 'list' ? facts.sets : []
  const groups = {
    all: sets,
    behind: sets.filter(set => set.nodes.behind > 0),
    broken: sets.filter(set => set.status === 'broken'),
  }
  const refusalText = (err: unknown) => {
    const read = geoSetRefusal(err)
    if (read?.code === 'GEO_SET_INVALID' && read.reason) return words.invalid[read.reason] ?? read.message ?? read.reason
    return read?.message ?? failureText(err, locale)
  }
  const startRefresh = (set: GeoSet) =>
    refresh.mutate(set.id, {
      onSuccess: () => toast.show(words.refreshSent),
      onError: (err) => toast.show(`${words.refreshFailed}: ${refusalText(err)}`, 'failed'),
    })
  const startReplace = (set: GeoSet, picked: File) => {
    if (uploadProblem(picked) === 'too-large') {
      toast.show(words.tooLarge, 'failed')
      return
    }
    replace.mutate(
      { id: set.id, file: picked },
      {
        onSuccess: (next) => {
          if (next.status === 'broken') toast.show(words.replacedBroken(next.name, next.error ?? words.noError), 'failed')
          else toast.show(words.replaced(next.name))
        },
        onError: (err) => toast.show(`${words.uploadFailed}: ${refusalText(err)}`, 'failed'),
      },
    )
  }
  const confirmDelete = () => {
    if (!deleting) return
    setDeleteError(null)
    remove.mutate(deleting.id, {
      onSuccess: () => {
        toast.show(words.deleted)
        setDeleting(null)
      },
      onError: (err) => {
        const read = geoSetRefusal(err)
        if (read?.code === 'GEO_SET_IN_USE') {
          setDeleting(null)
          setHeld(read.uses)
        } else setDeleteError(refusalText(err))
      },
    })
  }
  const menuItems = (set: GeoSet): MenuItem[] => {
    const actions = geoSetActions(set)
    const blocked = actions.deleteBlocked
    return [
      ...(actions.refresh ? [{ id: 'refresh', label: words.refresh, icon: 'rotateLeft' as const, onSelect: () => startRefresh(set) }] : []),
      ...(actions.replaceFile
        ? [
            {
              id: 'replace',
              label: words.replaceFile,
              icon: 'copy' as const,
              onSelect: () => {
                setReplacing(set)
                file.current?.click()
              },
            },
          ]
        : []),
      { id: 'rollout', label: words.rolloutAction, icon: 'arrowRight', ...(actions.rollout ? {} : { disabledReason: words.noVersionToSend }), onSelect: () => setRollingOut(set) },
      {
        id: 'delete',
        label: words.delete,
        icon: 'trash',
        tone: 'danger',
        divider: true,
        ...(blocked === 'builtin' ? { disabledReason: words.deleteBlocked.builtin } : {}),
        ...(blocked === 'checking' ? { disabledReason: words.deleteBlocked.checking } : {}),
        ...(blocked === 'used' ? { disabledReason: words.deleteBlocked.used(set.usedByRules) } : {}),
        onSelect: () => {
          setDeleteError(null)
          setDeleting(set)
        },
      },
    ]
  }
  const sourceWords = (set: GeoSet) => {
    switch (set.source.type) {
      case 'builtin':
        return words.sourceBuiltin(set.source.tag)
      case 'url':
        return set.source.sha256Source === 'manual' ? words.sourceUrlManual(set.source.url, set.source.refreshHours) : words.sourceUrl(set.source.url, set.source.refreshHours)
      case 'upload':
        return words.sourceUpload(set.source.filename)
    }
  }
  const stateNote = (set: GeoSet) => {
    const state = geoSetState(set)
    switch (state) {
      case 'broken-empty':
        return <p className={styles.danger}>{words.brokenEmpty(set.error ?? words.noError)}</p>
      case 'broken-update':
        return <p className={styles.danger}>{words.brokenUpdate(set.error ?? words.noError, set.current?.version ?? '')}</p>
      case 'checking':
        return <p className={styles.note}>{set.current ? words.checkingOver(set.current.version) : words.checkingFirst}</p>
      case 'verified':
        return null
    }
  }
  const checkedAt = (at: string) => {
    const seconds = Math.max(0, (now() - new Date(at).getTime()) / MS_IN_SECOND)
    return words.fetched(fmtAge(seconds, locale))
  }
  const term = search.trim().toLowerCase()
  const visible = groups[filter].filter(set => [set.name, set.kind, set.format, sourceWords(set), set.current?.version ?? ''].some(value => value.toLowerCase().includes(term)))
  return (
    <div className={styles.page}>
      <div className={styles.toolbar}>
        {!!sets.length && <div className={styles.chips}>
          {(['all', 'behind', 'broken'] as const).map(key => <Chip key={key} label={words.filters[key]} count={groups[key].length} active={filter === key} onClick={() => setFilter(key)} />)}
        </div>}
        <div className={styles.registryActions}>
          {!!sets.length && <Field label={words.search} labelHidden>{props => <Input {...props} fieldSize="sm" type="search"
            placeholder={words.search} value={search} onChange={e => setSearch(e.target.value)} />}</Field>}
          <Button icon={<Icon name="external" size="md" />} disabled={unavailable} onClick={() => setAdding('upload')}>
            {words.upload}
          </Button>
          <Button variant="primary" icon={<Icon name="plus" size="md" />} disabled={unavailable} onClick={() => setAdding('url')}>
            {words.addUrl}
          </Button>
        </div>
      </div>
      {attention && (attention.broken.length > 0 || attention.nodesBehind > 0) && (
        <Banner tone={attention.broken.length > 0 ? 'danger' : 'warn'}>
          {attention.broken.length > 0 && <div>{words.attentionBroken(attention.broken.join(', '))}</div>}
          {attention.nodesBehind > 0 && <div>{words.attentionBehind(attention.nodesBehind)}</div>}
        </Banner>
      )}
      {attention?.nodesFailed && (
        <QueryFailedLine retryLabel={words.retry} onRetry={() => void nodes.refetch()}>
          {words.attentionNodesFailed(failureText(nodes.error, locale))}
        </QueryFailedLine>
      )}
      {facts.state === 'unavailable' && (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{words.soonTitle}</h2>
          <p>{words.soonBody}</p>
        </div>
      )}
      {facts.state === 'loading' && <QueryLoading label={words.loading} />}
      {facts.state === 'failed' && <QueryFailed title={words.failed} body={failureText(list.error, locale)} retryLabel={words.retry} onRetry={() => void list.refetch()} />}
      {facts.state === 'empty' && (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{words.emptyTitle}</h2>
          <p>{words.emptyBody}</p>
        </div>
      )}
      {facts.state === 'list' && !visible.length && <p className={styles.empty}>{words.noHits}</p>}
      {!!visible.length && (
        <div className={styles.tableBox}>
          <table className={`${styles.table} ${styles.registryTable} ${styles.geoRegistry}`}>
            <caption><strong>{words.count(visible.length)}</strong> · {words.intro}</caption>
            <thead>
              <tr>
                <th>{words.colName}</th>
                <th>{words.colKind}</th>
                <th>{words.colSource}</th>
                <th>{words.colVersion}</th>
                <th>{words.colTags}</th>
                <th>{words.colUsed}</th>
                <th>{words.colNodes}</th>
                <th>{words.colState}</th>
                <th />
              </tr>
            </thead>
            <tbody>
              {visible.map((set) => {
                const state = geoSetState(set)
                const current = set.current
                return (
                  <tr key={set.id}>
                    <td><strong>{set.name}</strong></td>
                    <td className={styles.mono}>{set.kind}</td>
                    <td><div className={styles.note}>{sourceWords(set)}</div></td>
                    <td>
                      {/* The sum as the file came, the one the operator can compare with their own. */}
                      <div className={current ? styles.mono : styles.note} title={current ? `sha256 ${current.sourceSha256 ?? current.sha256}` : undefined}>
                        {current ? current.version : words.noCurrent}
                      </div>
                      {current && <div className={styles.note}>{checkedAt(current.fetchedAt)}</div>}
                    </td>
                    <td>{current ? words.tags(current.tagCount) : '—'}</td>
                    <td>{words.usedByRules(set.usedByRules)}</td>
                    <td>
                      <div className={set.nodes.behind > 0 ? styles.amber : styles.note} title={set.nodes.behind > 0 ? words.nodesBehindHint : undefined}>
                        {set.nodes.behind > 0 ? words.nodesBehind(set.nodes.behind, set.nodes.total) : words.nodesTotal(set.nodes.total)}
                      </div>
                    </td>
                    <td>{state === 'verified' ? <span className={styles.ok}>{words.status[state]}</span>
                      : <details><summary className={state === 'checking' ? styles.amber : styles.danger}>{words.status[state]}</summary>{stateNote(set)}</details>}</td>
                    <td>
                      <div className={styles.rowMenu}>
                        <Menu label={words.rowMenu(set.name)} items={menuItems(set)} />
                      </div>
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      <input
        ref={file}
        className={styles.hiddenInput}
        type="file"
        accept=".dat,.json,.mmdb"
        aria-label={replacing ? words.replaceField(replacing.name) : words.replaceFile}
        onChange={(e) => {
          const picked = e.target.files?.[0]
          e.target.value = ''
          if (picked && replacing) startReplace(replacing, picked)
        }}
      />
      {adding === 'url' && <AddUrlWindow onClose={() => setAdding(null)} />}
      {adding === 'upload' && <UploadWindow onClose={() => setAdding(null)} />}
      {rollingOut && <RolloutWindow set={rollingOut} onClose={() => setRollingOut(null)} />}
      {deleting && (
        <Confirm title={words.deleteTitle(deleting.name)} labels={{ confirm: words.delete, cancel: words.cancel }} tone="danger" state={{ busy: remove.isPending, error: deleteError }} onConfirm={confirmDelete} onClose={() => setDeleting(null)}>
          <p>{words.deleteBody}</p>
        </Confirm>
      )}
      {held && <InUseWindow uses={held} onClose={() => setHeld(null)} />}
    </div>
  )
}
