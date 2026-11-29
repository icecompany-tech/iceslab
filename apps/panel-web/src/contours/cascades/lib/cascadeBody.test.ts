import { describe, expect, it } from 'vitest'
import { DICT } from '@/contours/cascades/dict'
import { cascadeCreateBody, cascadeUpdateBody, isUntouched } from '@/contours/cascades/lib/cascadeBody'
import { appendPosition, movePosition, withUnderlay, type DirectionDraft } from '@/contours/cascades/lib/cascadeForm'
import { draftOfCascade, newDraft, subscriberRows, type CascadeDraft } from '@/contours/cascades/lib/draft'
import { buildFlow } from '@/contours/cascades/lib/flow'
import type { Cascade } from '@/lib/old/cascades'

const cascade = (over: Partial<Cascade> = {}): Cascade => ({
  id: 'c1',
  name: 'a4-test',
  enabled: true,
  mode: 'chain',
  hideHopsFromSub: true,
  autoProfile: false,
  hops: [],
  positions: [
    { position: 0, nodeIds: ['a'], entryProtocol: 'xray', linkProtocol: 'hy2', linkParams: { underlay: 'awg' } },
    { position: 1, nodeIds: ['b'], entryProtocol: null, linkProtocol: 'vless', linkParams: null },
  ],
  directions: [{ id: 'd1', tag: 1, countryCode: 'DE', nodeIds: ['c'], outboundId: null, linkProtocol: null, linkParams: null, linkPort: 24002 }],
  nextDirectionTag: 2,
  entryPolicy: null,
  createdAt: '',
  updatedAt: '',
  ...over,
})

const stored = () => draftOfCascade(cascade(), new Map(), true)
const edit = (over: Partial<CascadeDraft>) => ({ ...stored(), ...over })

describe('cascadeUpdateBody', () => {
  it('untouched form sends nothing, the entry policy and the consent included', () => {
    const body = cascadeUpdateBody(stored(), stored())
    expect(body).toEqual({})
    expect(isUntouched(body)).toBe(true)
  })

  it('a rename sends the name and no path, so a rename never hits the path gates', () => {
    expect(cascadeUpdateBody(stored(), edit({ name: ' a5 ' }))).toEqual({ name: 'a5' })
  })

  it('a switch sends only itself', () => {
    expect(cascadeUpdateBody(stored(), edit({ enabled: false }))).toEqual({ enabled: false })
    expect(cascadeUpdateBody(stored(), edit({ hideHops: false }))).toEqual({ hideHopsFromSub: false })
    expect(cascadeUpdateBody(stored(), edit({ autoProfile: true }))).toEqual({ autoProfile: true })
  })

  it('a pool edit sends positions and directions together, the id keeps the tag and no tag or port goes back', () => {
    const before = stored()
    const body = cascadeUpdateBody(before, { ...before, pools: before.pools.map((p, i) => (i === 1 ? { ...p, nodeIds: ['b', 'e'] } : p)) })
    expect(body.positions?.[1]?.nodeIds).toEqual(['b', 'e'])
    expect(body.directions).toEqual([{ id: 'd1', countryCode: 'DE', nodeIds: ['c'] }])
    expect(JSON.stringify(body)).not.toMatch(/"tag"|linkPort/)
  })

  it('a leg nobody touched stays absent, the touched one carries its whole params', () => {
    const before = stored()
    const body = cascadeUpdateBody(before, { ...before, pools: before.pools.map((p, i) => (i === 1 ? { ...p, linkParams: withUnderlay(p.linkParams, 'awg'), linkTouched: true } : p)) })
    expect(body.positions?.[0]).not.toHaveProperty('linkParams')
    expect(body.positions?.[1]?.linkParams).toEqual({ underlay: 'awg' })
  })

  it('a moved position sends its own leg, the server would hand it to the neighbour by number', () => {
    const before = cascade({ positions: [...cascade().positions, { position: 2, nodeIds: ['f'], entryProtocol: null, linkProtocol: 'vless', linkParams: { underlay: 'awg' } }] })
    const draft = draftOfCascade(before, new Map(), true)
    const body = cascadeUpdateBody(draft, { ...draft, pools: movePosition(draft.pools, 1, 1) })
    expect(body.positions?.[1]).toMatchObject({ nodeIds: ['f'], linkParams: { underlay: 'awg' } })
    expect(body.positions?.[2]).toMatchObject({ nodeIds: ['b'], linkParams: null })
  })

  it('a new transit says "nothing" for its leg out loud', () => {
    const draft = stored()
    const body = cascadeUpdateBody(draft, { ...draft, pools: appendPosition(draft.pools, 9).map((p) => (p.key === 9 ? { ...p, nodeIds: ['g'] } : p)) })
    expect(body.positions?.[2]).toMatchObject({ nodeIds: ['g'], linkParams: null })
  })

  it('the consent lives on one request and only when asked', () => {
    expect(cascadeUpdateBody(stored(), edit({ name: 'x' }), true)).toEqual({ name: 'x', confirmEntryChange: true })
  })

  it('the entry policy goes only when changed, null clears', () => {
    const on = draftOfCascade(cascade({ entryPolicy: { id: 'p', name: 'n', ordinal: 1 } }), new Map(), true)
    expect(cascadeUpdateBody(on, on)).toEqual({})
    expect(cascadeUpdateBody(on, { ...on, entryPolicyId: null })).toEqual({ entryPolicyId: null })
  })

  it('a server without the field never gets the key', () => {
    const old = draftOfCascade(cascade({ entryPolicy: undefined }), new Map(), false)
    expect(old.entryPolicyId).toBeUndefined()
    expect(cascadeUpdateBody(old, { ...old, name: 'x' })).toEqual({ name: 'x' })
  })

  it('an unsaved hops cascade stays hops until a path edit moves it', () => {
    const legacy = cascade({ positions: [], directions: [], mode: 'balancer', hops: [{ id: 'h0', nodeId: 'a', nodeName: 'a', position: 0, entryProtocol: 'xray', linkProtocol: 'xray' }, { id: 'h1', nodeId: 'c', nodeName: 'c', position: 1, entryProtocol: null, linkProtocol: null }] })
    const draft = draftOfCascade(legacy, new Map([['c', { countryCode: 'DE' }]]), true)
    expect(cascadeUpdateBody(draft, { ...draft, name: 'x' })).toEqual({ name: 'x' })
    expect(draft.directions[0]).toMatchObject({ id: null, countryCode: 'DE', nodeIds: ['c'] })
  })
})

describe('cascadeCreateBody', () => {
  it('preserves an explicitly selected Auto subscription on creation', () => {
    expect(cascadeCreateBody({ ...newDraft(true), autoProfile: true }).autoProfile).toBe(true)
  })

  it('a policy goes only where it acts, xray entries pick their own', () => {
    const draft: CascadeDraft = { ...newDraft(true), name: 'n', entryPolicyId: 'p' }
    expect(cascadeCreateBody(draft)).not.toHaveProperty('entryPolicyId')
    expect(cascadeCreateBody({ ...draft, pools: draft.pools.map((p) => ({ ...p, entryProtocol: 'hysteria' as const })) }).entryPolicyId).toBe('p')
  })

  it('nodes picked out of order come back without the empty rows', () => {
    const draft = newDraft(true)
    const body = cascadeCreateBody({ ...draft, name: 'n', pools: draft.pools.map((p) => ({ ...p, nodeIds: ['', 'a'] })), directions: draft.directions.map((d) => ({ ...d, countryCode: 'DE', nodeIds: ['b', ''] })) })
    expect(body.positions[0]?.nodeIds).toEqual(['a'])
    expect(body.directions[0]?.nodeIds).toEqual(['b'])
  })
})

describe('Hysteria subscription preview', () => {
  it('uses the country for one exit and a single Auto line for several exits, including when the xray Auto option is off', () => {
    const draft = stored()
    const entry = draft.pools[0]!
    entry.entryProtocol = 'hysteria'
    const rows = () => subscriberRows(draft, () => undefined, { awg31: undefined, failed: false })
    expect(rows()).toEqual([{ kind: 'hysteria', country: 'DE' }])
    draft.directions.push({ ...draft.directions[0]!, key: 4, countryCode: 'NL', nodeIds: ['n3'] })
    expect(rows()).toEqual([{ kind: 'hysteria', country: null }])
    entry.nodeIds = []
    expect(rows()).toEqual([])
  })
})

describe('exit selection in the scheme and preview', () => {
  it.each([
    ['xray', false, ['direction', 'direction'], false, DICT.en.exitClientPicks],
    ['xray', true, ['auto', 'direction', 'direction'], true, DICT.en.exitClientOrAuto],
    ['hysteria', false, ['hysteria'], true, DICT.en.exitAutoPolicy],
    ['amneziawg', true, ['awg'], true, DICT.en.exitAutoPolicy],
  ] as const)('%s entry with Auto preference %s', (protocol, autoProfile, kinds, diamond, caption) => {
    const draft = stored()
    const entry = draft.pools[0]!
    entry.entryProtocol = protocol
    entry.nodeIds.push('a2')
    const exit = draft.directions[0]!
    exit.nodeIds.push('c2')
    const outbound: DirectionDraft = { ...exit, key: 9, countryCode: 'SE', nodeIds: [], outboundId: 'o1' }
    draft.directions.push(outbound)
    draft.autoProfile = autoProfile
    const preview = () => subscriberRows(draft, id => id, { awg31: true, failed: false }).map(row => row.kind)
    const flow = () => buildFlow({ ...draft, nodeById: new Map(), outboundById: null }, DICT.en)
    expect(preview()).toEqual(kinds)
    const columns = flow().columns
    expect(columns[0]).toMatchObject({ caption: DICT.en.entryPool })
    expect(columns.at(-1)?.caption).toBe(caption)
    expect(Boolean(columns.at(-1)?.diamond)).toBe(diamond)
    expect(columns.at(-1)?.groups[0]?.balancer).toBe(DICT.en.balancer)
    const transit = draft.pools[1]!
    const transitIds = transit.nodeIds
    transit.nodeIds = ['']
    expect(preview()).toEqual([])
    expect(flow().columns.at(-1)?.diamond).toBeUndefined()
    transit.nodeIds = transitIds
    expect(preview()).toEqual(kinds)
    outbound.outboundId = null
    expect(flow().columns.at(-1)?.diamond).toBeUndefined()
    expect(flow().columns.at(-1)?.caption).toBeUndefined()
    expect(flow().columns.at(-1)?.groups[0]?.balancer).toBe(DICT.en.balancer)
    expect(preview()).not.toContain('auto')
    expect(draft.autoProfile).toBe(autoProfile)
    outbound.outboundId = 'o1'
    draft.hideHops = false
    draft.enabled = false
    expect(preview()).toEqual([])
    expect(flow().columns.at(-1)?.diamond).toBeUndefined()
    draft.enabled = true
    entry.nodeIds = ['']
    expect(preview()).toEqual([])
    expect(flow().columns.at(-1)?.diamond).toBeUndefined()
  })
})
