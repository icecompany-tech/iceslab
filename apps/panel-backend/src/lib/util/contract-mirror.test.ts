import { describe, expect, it } from 'vitest';
import { readdirSync, readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  ENGINE_NAMES,
  GEO_ASSET_NAME,
  LINK_TUNNEL_IFACE_PREFIX,
  PROTOCOL_NAMES,
  XRAY_SUBPROTOCOLS,
  type NodePolicyDrawn,
} from '@iceslab/shared';
import { AWG_PUSH_INJECTED_KEYS, AmneziawgConfigSchema } from '../../modules/inbounds/inbounds.schemas.js';

/**
 * The hand-written mirror between `packages/shared/src/transport.ts` and the
 * agent guards the SHAPE of the wire. It does not guard the COMPOSITION of the
 * enumerations, and TypeScript cannot: JSON arrives parsed as whatever it was
 * declared to be, so a name the agent answers with and the union omits is
 * simply mistyped, silently, forever.
 *
 * That is not hypothetical. `EngineName` shipped as three names on 2026-09-11
 * while four adapters answer `Engine()` with something else (amneziawg, naive,
 * mieru, mtproto). The type lied about the wire from the moment the node began
 * reporting engines, and it was found by reading the Go source by hand.
 *
 * ⚠ WHEN THIS MATTERS: the day a NEW ADAPTER is added to the agent. That is the
 * moment the lists diverge, not some gradual drift, so this test has to exist
 * BEFORE that happens rather than be written after the next one is found.
 *
 * WHAT IT DOES NOT COVER, so nobody gives it a wider reputation than it has:
 *   - unions with no counterpart in Go (RoutingPresetId and friends);
 *   - disagreements of SHAPE rather than composition, which is what the
 *     one-commit rule for transport.ts and dto.go is for;
 *   - protocols the sing-box adapter serves dynamically, see below.
 */
const AGENT_CORES = join(
  dirname(fileURLToPath(import.meta.url)),
  '../../../../../apps/node/internal/core',
);

/** Every `adapter.go` under internal/core, read once. */
function adapterSources(): { pkg: string; src: string }[] {
  return readdirSync(AGENT_CORES, { withFileTypes: true })
    .filter((e) => e.isDirectory())
    .map((e) => ({ pkg: e.name, path: join(AGENT_CORES, e.name, 'adapter.go') }))
    .filter((e) => {
      try {
        readFileSync(e.path);
        return true;
      } catch {
        // Not every package under core/ is an adapter (subprocess is a helper).
        return false;
      }
    })
    .map((e) => ({ pkg: e.pkg, src: readFileSync(e.path, 'utf8') }));
}

describe('the wire enumerations against the agent that fills them', () => {
  it('names every engine an adapter can answer with', () => {
    // `func (a *Adapter) Engine() string { return "xray" }`, one per adapter.
    const found = new Map<string, string>();
    for (const { pkg, src } of adapterSources()) {
      const m = /func \(a \*Adapter\) Engine\(\) string \{\s*return "([a-z0-9-]+)"/.exec(src);
      if (m) found.set(m[1]!, pkg);
    }

    // If the regex stops matching, this test must FAIL rather than pass on an
    // empty set. A guard that silently checks nothing is worse than none: it
    // reports safety it is not providing. Seven adapters answer today.
    expect(
      found.size,
      'no Engine() method matched, so the shape of the Go source changed and ' +
        'this test is checking nothing. Fix the pattern, do not delete the test.',
    ).toBeGreaterThanOrEqual(7);

    const missing = [...found].filter(([engine]) => !(ENGINE_NAMES as readonly string[]).includes(engine));
    expect(
      missing.map(([engine, pkg]) => `${engine} (${pkg})`),
      'these engines are answered by the agent and missing from EngineName in ' +
        'packages/shared/src/transport.ts, so anything typed as EngineName is ' +
        'lying about what arrives',
    ).toEqual([]);
  });

  it('names every protocol an adapter declares', () => {
    // `const Name = "hysteria"` at package level, one per adapter.
    const found = new Map<string, string>();
    for (const { pkg, src } of adapterSources()) {
      const m = /^const Name = "([a-z0-9-]+)"/m.exec(src);
      if (m) found.set(m[1]!, pkg);
    }
    expect(
      found.size,
      'no `const Name` matched, so the shape of the Go source changed and this ' +
        'test is checking nothing. Fix the pattern, do not delete the test.',
    ).toBeGreaterThanOrEqual(8);

    const missing = [...found].filter(
      ([protocol]) => !(PROTOCOL_NAMES as readonly string[]).includes(protocol),
    );
    expect(
      missing.map(([protocol, pkg]) => `${protocol} (${pkg})`),
      'these protocols are declared by the agent and missing from ProtocolName',
    ).toEqual([]);
  });

  it('names the same cores in the env blocks, the agent that reads them and EngineName (E42)', () => {
    // The node's intended cores are the env blocks its bootstraps write, read
    // by the agent (declared.go envBlockEngines) and stored as EngineName. A
    // block named otherwise would be a core installed and never intended.
    const scriptsDir = join(AGENT_CORES, '../../scripts');
    const blocks = new Set<string>();
    for (const f of readdirSync(scriptsDir).filter((n) => /^bootstrap-.*\.sh$/.test(n))) {
      for (const m of readFileSync(join(scriptsDir, f), 'utf8').matchAll(/node_env_block ([a-z0-9]+)/g)) {
        blocks.add(m[1]!);
      }
    }
    expect(blocks.size, 'no node_env_block matched in the bootstraps: this test checks nothing').toBeGreaterThanOrEqual(7);
    expect([...blocks].sort()).toEqual([...ENGINE_NAMES].sort());

    const declared = readFileSync(join(AGENT_CORES, '../server/declared.go'), 'utf8');
    const list = /^var envBlockEngines = \[\]string\{([^}]*)\}/m.exec(declared)?.[1];
    expect(list, 'envBlockEngines was not found in declared.go').toBeDefined();
    const agent = [...list!.matchAll(/"([a-z0-9]+)"/g)].map((m) => m[1]!);
    expect(agent.sort()).toEqual([...ENGINE_NAMES].sort());
  });

  it('does not check the other direction, and here is why', () => {
    // ProtocolName carries anytls and shadowtls, and NO adapter declares them:
    // the sing-box adapter's `const Name` says "tuic" while its Name() returns
    // `a.protocol`, chosen at construction. So "every name in the union is
    // declared by some adapter" is FALSE by design, and asserting it would turn
    // a correct contract into a red test.
    //
    // Kept as a statement rather than a comment on the tests above, because the
    // obvious next edit somebody makes to this file is to add the symmetric
    // check.
    const declaredByNoAdapter = ['anytls', 'shadowtls'];
    for (const p of declaredByNoAdapter) {
      expect(PROTOCOL_NAMES as readonly string[]).toContain(p);
    }
  });
});

/**
 * The `chain` block, key by key, against the Go struct that decodes it.
 *
 * The one-commit rule guards the SHAPE of the wire by asking a human to change
 * both files together. That works when something exercises the pair soon
 * after: a rename breaks a push and somebody notices. This block ships BEFORE
 * anything renders or reads it, by design, so a rename on either side would sit
 * there silently until phase 4 pushed a config the agent decodes into zeroes.
 *
 * So the keys are pinned from here while nothing else can catch them. This is
 * not a general shape checker and does not pretend to be: it reads the JSON
 * tags of two structs and compares them with the names this side sends.
 */
const DTO_GO = join(
  dirname(fileURLToPath(import.meta.url)),
  '../../../../../apps/node/internal/dto/dto.go',
);

const SHARED_TRANSPORT_TS = join(
  dirname(fileURLToPath(import.meta.url)),
  '../../../../../packages/shared/src/transport.ts',
);

const CONTRACT_GO = join(
  dirname(fileURLToPath(import.meta.url)),
  '../../../../../packages/contract/contract.go',
);

type JsonField = { key: string; optional: boolean };

function goStructBody(file: string, struct: string): string | undefined {
  const src = readFileSync(file, 'utf8');
  return new RegExp(`type ${struct} struct \\{([\\s\\S]*?)\\n\\}`).exec(src)?.[1];
}

function jsonFieldsOf(struct: string, file = DTO_GO): JsonField[] {
  const body = goStructBody(file, struct);
  if (body === undefined) return [];
  return [...body.matchAll(/`json:"([^",]+)(?:,([^"]+))?"`/g)].map((m) => ({
    key: m[1]!,
    optional: m[2]?.split(',').includes('omitempty') ?? false,
  }));
}

/** JSON keys of one Go struct, in declaration order, `omitempty` stripped. */
function jsonKeysOf(struct: string, file = DTO_GO): string[] {
  return jsonFieldsOf(struct, file).map(({ key }) => key);
}

function tsInterfaceBody(name: string): string | undefined {
  const src = readFileSync(SHARED_TRANSPORT_TS, 'utf8');
  return new RegExp(`(?:export\\s+)?interface\\s+${name}\\s*\\{([\\s\\S]*?)\\n\\}`).exec(src)?.[1];
}

function tsFieldsOf(name: string): JsonField[] {
  const body = tsInterfaceBody(name);
  if (body === undefined) return [];
  return [...body.matchAll(/^\s*([A-Za-z_]\w*)(\?)?\s*:/gm)].map((m) => ({
    key: m[1]!,
    optional: m[2] === '?',
  }));
}

describe('the chain block against the agent that will decode it', () => {
  it('carries the seven legacy keys plus optional GRE on every decoder', () => {
    const legacyKeys = ['engine', 'config', 'socks', 'socksPassword', 'userCore', 'tunnels', 'linkIngress'];
    // GRE was added beside the existing tunnel fields; linkIngress remains the
    // final legacy field. Compare this exact declaration order on every side.
    const expectedKeys = ['engine', 'config', 'socks', 'socksPassword', 'userCore', 'tunnels', 'greTunnels', 'linkIngress'];
    const shared = tsFieldsOf('NodeChain');
    const dto = jsonFieldsOf('NodeChain');
    const contract = jsonFieldsOf('NodeChain', CONTRACT_GO);

    // Fails rather than passes empty: if the struct is renamed or the file
    // moves, this test has to say so instead of checking nothing.
    expect(
      dto.length,
      'NodeChain was not found in dto.go, so this test is checking nothing. ' +
        'Fix the pattern or the struct name, do not delete the test.',
    ).toBe(expectedKeys.length);
    // `userCore` joined in К6 and is the reason this guard earns its keep: it
    // carries the drawing the user's core renders while the chain process holds
    // the chain, and it ships before anything reads it, so a rename on either
    // side would sit silent until a push decoded into zeroes and an entry
    // quietly egressed from its own country. `tunnels` joined in Ф8.1 the same
    // way, ahead of the agent that raises them. `linkIngress` in A-111: a port
    // decoded into 0 there is a leg the firewall never opens.
    expect(shared.map(({ key }) => key)).toEqual(expectedKeys);
    expect(dto.map(({ key }) => key)).toEqual(expectedKeys);
    expect(contract.map(({ key }) => key)).toEqual(expectedKeys);
    expect(dto.filter(({ key }) => key !== 'greTunnels').map(({ key }) => key)).toEqual(legacyKeys);
    expect(contract.filter(({ key }) => key !== 'greTunnels').map(({ key }) => key)).toEqual(legacyKeys);
    expect(shared).toEqual(dto);
    expect(contract).toEqual(dto);
    expect(shared.find(({ key }) => key === 'greTunnels')?.optional).toBe(true);
    expect(dto.find(({ key }) => key === 'greTunnels')?.optional).toBe(true);
    expect(contract.find(({ key }) => key === 'greTunnels')?.optional).toBe(true);

    // GRE is an optional decoder-side addition (`?`/`omitempty`), not a new
    // legacy Fastify request permission. The exact element shape is guarded so
    // an agent can accept the field without silently dropping any GRE value.
    const gre = tsFieldsOf('ChainGreTunnel');
    const expectedGreKeys = [
      'linkId',
      'revision',
      'iface',
      'localOuter',
      'remoteOuter',
      'localInnerCidr',
      'remoteInner',
      'mtu',
    ];
    expect(gre.map(({ key }) => key)).toEqual(expectedGreKeys);
    expect(gre.some(({ optional }) => optional)).toBe(false);
    expect(jsonFieldsOf('ChainGRETunnel')).toEqual(gre);
    expect(jsonFieldsOf('ChainGRETunnel', CONTRACT_GO)).toEqual(gre);
    expect(jsonKeysOf('ChainLinkIngress')).toEqual(['port', 'transports', 'allowFrom']);
  });

  it('carries the node policy report on both sides (A-232)', () => {
    // A key renamed on one side decodes into nothing on the other, and the
    // panel then reads "no report" from an agent that sent one.
    expect(jsonKeysOf('HealthcheckResponse')).toContain('policy');
    expect(jsonKeysOf('PolicyDrawn')).toEqual(['drawing', 'notDrawn', 'renderedAt']);
    expect(jsonKeysOf('PolicyNotDrawn')).toEqual(['exit', 'direction']);
    const drawn: NodePolicyDrawn = { drawing: 'none', notDrawn: [{ exit: 'x', direction: 1 }], renderedAt: '' };
    expect(Object.keys(drawn)).toEqual(['drawing', 'notDrawn', 'renderedAt']);
    expect(Object.keys(drawn.notDrawn[0]!)).toEqual(['exit', 'direction']);
  });

  it('carries the roster batch on both sides (A-112)', () => {
    // A renamed key decodes into an empty batch on the agent, which answers
    // 200 with no results: every user of the push counted failed, none sent.
    expect(jsonKeysOf('AddUsersRequest')).toEqual(['users']);
    expect(jsonKeysOf('AddUsersResponse')).toEqual(['results']);
    expect(jsonKeysOf('AddUsersResult')).toEqual(['userId', 'ok', 'error']);
  });

  it('carries the three tunnel keys on both sides, and one interface prefix', () => {
    // Phase 8. A tunnel whose `conf` key decoded into "" on the agent would be
    // an interface raised with no config and a leg with nothing under it.
    expect(jsonKeysOf('ChainTunnel')).toEqual(['iface', 'conf', 'listenPort']);
    // The prefix is the agent's guard against a tunnel named after an
    // interface that is not ours, so the two copies have to say the same word.
    const goPrefix = /^const ChainTunnelIfacePrefix = "([^"]+)"/m.exec(readFileSync(DTO_GO, 'utf8'))?.[1];
    expect(goPrefix, 'ChainTunnelIfacePrefix was not found in dto.go').toBe(LINK_TUNNEL_IFACE_PREFIX);
  });

  it('carries every user-core key on both sides', () => {
    // A union by engine since phase 6: xray carries `fragments`, a hysteria
    // entry carries `socks`. Go has no sum type, so the agent holds both halves
    // as optional fields and refuses a block whose halves do not match its
    // engine. A key renamed on one side would decode into an empty half, and an
    // empty half on a hysteria entry is a core with no hand-off: every user out
    // of the entry country with a working connection.
    // amneziawg joined in phase 7 with `tproxy`, ahead of the door, and the
    // 3.1 interface's `tproxy3` in t07-6b.
    expect(jsonKeysOf('ChainUserCore')).toEqual(['engine', 'fragments', 'socks', 'tproxy', 'tproxy3']);
  });

  it('carries the two tproxy keys on both sides', () => {
    // A port and ONE number for mark and table. A `table` key appearing here
    // is a second number to keep apart from the first, which is the decision
    // of 23.09 undone.
    expect(jsonKeysOf('ChainUserCoreTProxy')).toEqual(['port', 'mark']);
  });

  it('carries the three hand-off keys on both sides', () => {
    // A PORT, not an address: the agent writes 127.0.0.1 itself. If this ever
    // grows an `addr`, that is a panel able to point hysteria's users at any
    // machine it likes, and it should be a decision, not a drift.
    expect(jsonKeysOf('ChainUserCoreSocks')).toEqual(['port', 'username', 'password']);
  });

  it('carries both socks keys on both sides', () => {
    expect(jsonKeysOf('ChainSocks')).toEqual(['tag', 'port']);
  });

  it('answers with the same four keys as the panel reads back', () => {
    // The other direction of the same block: what the agent SAYS about its
    // chain. `reservedPorts` moved in here from a core's list on 2026-09-22,
    // because reporting them there said "xray holds 26000" about a port the
    // chain holds; the panel's port check reads this key by name.
    expect(jsonKeysOf('ChainStatusDto')).toEqual([
      'running',
      'version',
      'error',
      'reservedPorts',
    ]);
  });

  it('keeps the block optional on the request, beside the cascade it replaces', () => {
    // Optional on the wire is what lets it ship before anything reads it, and
    // what lets an older agent keep running on `cascade` through the one
    // transitional release when both travel.
    const src = readFileSync(DTO_GO, 'utf8');
    const req = /type ApplyInboundsRequest struct \{([\s\S]*?)\n\}/.exec(src)?.[1] ?? '';
    expect(req).toContain('`json:"chain,omitempty"`');
    expect(req).toContain('`json:"cascade,omitempty"`');
  });
});

/**
 * The geo block (phase 9.2), key by key. It ships with its agent, but a rename
 * on one side would decode into a push with no files, which the agent applies
 * without a single list: every `ext:` rule then fails on the node, and every
 * built-in one quietly reads what the xray installer left behind.
 */
describe('the geo block against the agent that decodes it', () => {
  it('carries the same keys on both sides', () => {
    const geo = jsonKeysOf('NodeGeo');
    expect(geo.length, 'NodeGeo was not found in dto.go, so this test is checking nothing').toBe(2);
    expect(geo).toEqual(['version', 'files']);
    expect(jsonKeysOf('NodeGeoFile')).toEqual(['name', 'sha256', 'size', 'reader']);
    expect(jsonKeysOf('GeoFileDto')).toEqual(['name', 'sha256', 'size']);
    expect(jsonKeysOf('GeoStatusDto')).toEqual(['version', 'files']);
    expect(jsonKeysOf('GeoMissingResponse')).toEqual(['error', 'message', 'files']);
  });

  it('keeps the block optional on the request and on the healthcheck', () => {
    const src = readFileSync(DTO_GO, 'utf8');
    const req = /type ApplyInboundsRequest struct \{([\s\S]*?)\n\}/.exec(src)?.[1] ?? '';
    expect(req).toContain('`json:"geo,omitempty"`');
    const health = /type HealthcheckResponse struct \{([\s\S]*?)\n\}/.exec(src)?.[1] ?? '';
    expect(health).toContain('`json:"geo,omitempty"`');
  });

  it('allows the same file names on both sides', () => {
    // The agent refuses a name the panel sends, or accepts a path the panel
    // never would, the day the two patterns part.
    const store = readFileSync(
      join(dirname(fileURLToPath(import.meta.url)), '../../../../../apps/node/internal/geo/store.go'),
      'utf8',
    );
    const go = /^var assetName = regexp\.MustCompile\(`([^`]+)`\)/m.exec(store)?.[1];
    expect(go, 'assetName was not found in internal/geo/store.go').toBeDefined();
    expect(go).toBe(GEO_ASSET_NAME.source);
  });
});

/**
 * The xray subprotocols, against the agent's own list of what it knows.
 *
 * The inbound config travels as raw JSON, so no Go struct carries the enum and
 * the key checks above cannot see it. What the agent knows is the switch in
 * validateSubprotocol, and it matters in both directions: a name the panel
 * saves and the agent has never heard of is refused on the node (loud, and
 * wrong), and a name the agent knows and the panel does not is dead code. The
 * dangerous version, an unknown name rendered as vless, is what that function
 * exists to stop.
 */
describe('the xray subprotocols against the agent', () => {
  const XRAY_CONFIG_GO = join(
    dirname(fileURLToPath(import.meta.url)),
    '../../../../../apps/node/internal/core/xray/config.go',
  );

  it('names every subprotocol on both sides', () => {
    const src = readFileSync(XRAY_CONFIG_GO, 'utf8');
    const body = /func \(c \*InboundConfig\) validateSubprotocol\(\) error \{([\s\S]*?)\n\}/.exec(src)?.[1];
    expect(
      body,
      'validateSubprotocol was not found in config.go, so this test is checking nothing. ' +
        'Fix the pattern, do not delete the test.',
    ).toBeDefined();
    // Case literals, plus the named constants the socks/http case uses.
    const consts = new Map(
      [...src.matchAll(/^\s*(subprotocol\w+)\s*=\s*"([a-z]+)"/gm)].map((m) => [m[1]!, m[2]!]),
    );
    const known = new Set<string>();
    for (const m of body!.matchAll(/case ([^:]+):/g)) {
      for (const part of m[1]!.split(',').map((s) => s.trim())) {
        const lit = /^"([a-z]*)"$/.exec(part)?.[1];
        const value = lit ?? consts.get(part);
        if (value) known.add(value);
      }
    }
    expect([...known].sort()).toEqual([...XRAY_SUBPROTOCOLS].sort());
  });
});

/**
 * The AmneziaWG inbound against the agent that decodes it (A-105).
 *
 * No dto.go struct carries it: inbound.go decodes it with its own. The wire
 * type in transport.ts is held equal to AmneziawgConfigSchema plus the pushed
 * keys at compile time (inbounds.schemas.ts); this holds the schema plus the
 * same keys equal to the Go tags, so the three agree.
 */
describe('the amneziawg inbound against the agent', () => {
  const INBOUND_GO = join(
    dirname(fileURLToPath(import.meta.url)),
    '../../../../../apps/node/internal/core/amneziawg/inbound.go',
  );
  const goKeys = (struct: string): string[] => {
    const body = new RegExp(`type ${struct} struct \\{([\\s\\S]*?)\\n\\}`).exec(readFileSync(INBOUND_GO, 'utf8'))?.[1];
    return body === undefined ? [] : [...body.matchAll(/`json:"([^",]+)(?:,omitempty)?"`/g)].map((m) => m[1]!);
  };

  it('carries the same keys on both sides', () => {
    const wire = goKeys('inboundCfgWire');
    expect(wire.length, 'inboundCfgWire was not found in inbound.go, so this test is checking nothing').toBeGreaterThan(0);
    expect([...wire].sort()).toEqual(
      [...Object.keys(AmneziawgConfigSchema.shape), ...AWG_PUSH_INJECTED_KEYS].sort(),
    );
    expect([...goKeys('obfuscationCfg')].sort()).toEqual(
      Object.keys(AmneziawgConfigSchema.shape.obfuscation.shape).sort(),
    );
  });
});
