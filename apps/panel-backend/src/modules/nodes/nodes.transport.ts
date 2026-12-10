import { fetch, Agent } from 'undici';
import { checkServerIdentity, type PeerCertificate } from 'node:tls';
import type {
  ConfirmCertResponse,
  RotateCertRequest,
  RotateCertResponse,
  AddUserRequest,
  AddUsersRequest,
  AddUsersResponse,
  RemoveUserRequest,
  GetStatsResponse,
  HealthcheckResponse,
  HostMetricsResponse,
  NodeErrorResponse,
  ApplyInboundsRequest,
  ApplyInboundsResponse,
  UfwPortsResponse,
  GeoAssetsResponse,
  GeoFileDto,
  ConnLogTraceResponse,
  ConnLogClearResponse,
} from '@iceslab/shared';
import { bootstrapCa, getPanelClientCert } from '../keygen/keygen.service.js';

const DEFAULT_TIMEOUT_MS = 10_000;
const ADD_USERS_TIMEOUT_MS = 60_000;

// Shared HTTPS agent for ALL panel→node calls. undici reuses TCP+TLS
// connections within an Agent's pool, so /healthz and /metrics polls hit
// every node every 15s without paying handshake cost on each tick. Built
// lazily on first call (CA material requires DB roundtrip via bootstrapCa)
// and never closed, agent lifetime = process lifetime.
//
// If the CA rotates we'd need to reset this; today the CA is bootstrapped
// once at install and is treated as immutable. Slice for cert rotation later.
let sharedAgent: Agent | null = null;
let sharedAgentPromise: Promise<Agent> | null = null;

export interface MtlsOverride {
  /** PEM of the CA cert used to verify node server certs. */
  caCertPem: string;
  /** Panel-client leaf cert (clientAuth-only, signed by CA). */
  panelClientCertPem: string;
  panelClientKeyPem: string;
}

/** The mTLS material every connection to a node presents and trusts. */
async function mtlsMaterial(override?: MtlsOverride): Promise<{ ca: string; cert: string; key: string }> {
  if (override) {
    return { ca: override.caCertPem, cert: override.panelClientCertPem, key: override.panelClientKeyPem };
  }
  const ca = await bootstrapCa();
  const panelClient = await getPanelClientCert();
  return { ca: ca.certPem, cert: panelClient.certPem, key: panelClient.privateKeyPem };
}

/** What a node presented on one handshake. */
export interface PresentedCert {
  /** sha256 hex of the leaf's DER, lowercase, no colons. */
  fingerprint: string;
  /** As Node gives it, e.g. "DNS:a.example, IP Address:1.2.3.4"; "" without SANs. */
  subjectAltName: string;
  /** The leaf's notAfter (A-221: the end of a node whose agent does not report it). */
  notAfter: Date;
}

/** Node's colon-separated uppercase sha256 as the agent and keygen write it. */
function plainFingerprint(colons: string): string {
  return colons.replace(/:/g, '').toLowerCase();
}

async function getSharedAgent(override?: MtlsOverride): Promise<Agent> {
  // Test injections must always build a fresh agent, they pass
  // synthetic CAs that mustn't leak between cases.
  if (override) {
    return new Agent({
      connect: {
        ca: override.caCertPem,
        cert: override.panelClientCertPem,
        key: override.panelClientKeyPem,
        rejectUnauthorized: true,
      },
      keepAliveTimeout: 30_000,
      keepAliveMaxTimeout: 60_000,
    });
  }

  if (sharedAgent) return sharedAgent;
  if (sharedAgentPromise) return sharedAgentPromise;

  sharedAgentPromise = (async () => {
    // CA cert: trust anchor for verifying node server certs.
    // Panel-client cert: clientAuth-only leaf signed by CA. Slice S6:
    // we no longer present the CA itself as our TLS leaf, which used to
    // mean any compromised node could impersonate the panel to its peers.
    const ca = await bootstrapCa();
    const panelClient = await getPanelClientCert();
    const agent = new Agent({
      connect: {
        ca: ca.certPem,
        cert: panelClient.certPem,
        key: panelClient.privateKeyPem,
        rejectUnauthorized: true,
      },
      // undici defaults are conservative for short-lived connections; we
      // want long-lived pools because we poll the same N hosts forever.
      keepAliveTimeout: 30_000,
      keepAliveMaxTimeout: 60_000,
      // Per-origin connection pool size. 2 is plenty: simultaneous calls
      // to the same node are rare (cron + occasional admin click).
      connections: 2,
    });
    sharedAgent = agent;
    return agent;
  })();
  return sharedAgentPromise;
}

/**
 * Tear down the shared agent, called on graceful shutdown so node-side
 * sockets get FIN'd cleanly instead of half-open.
 */
export async function closeNodeTransport(): Promise<void> {
  if (sharedAgent) {
    const a = sharedAgent;
    sharedAgent = null;
    sharedAgentPromise = null;
    await a.close();
  }
}

interface NodeFailureBody extends NodeErrorResponse {
  confirmedInboundIds?: unknown;
  rosterReceipt?: unknown;
}

export interface ConfirmedRosterScope {
  onlyInboundIds: string[];
  rosterReceipt: string;
}

export class NodeRequestError extends Error {
  constructor(
    message: string,
    public readonly status: number,
    public readonly body: NodeFailureBody | null,
  ) {
    super(message);
    this.name = 'NodeRequestError';
  }
}

export interface NodeTransportTarget {
  /** Host[:port] without scheme (matches what's stored in `nodes.address`). */
  address: string;
}

interface RequestOptions {
  timeoutMs?: number;
  noRedirect?: boolean;
}

/**
 * Panel→node mTLS REST client. One instance per outgoing call (no pooling
 * yet, calls are infrequent and each one rebuilds the TLS agent). The CA
 * cert (via {@link bootstrapCa}) verifies the node's server cert. The
 * panel-client leaf (via {@link getPanelClientCert}), clientAuth-only,
 * signed by the CA, is what the panel actually presents on handshake;
 * the CA private key never appears in a TLS exchange (slice S6).
 *
 * Tests can pass an `MtlsOverride` to inject a synthetic bundle without
 * touching the live `keygen_ca` table.
 */
export class NodeTransport {
  constructor(
    private readonly node: NodeTransportTarget,
    private readonly mtlsOverride?: MtlsOverride,
  ) {}

  private buildUrl(path: string): string {
    // node.address is admin-supplied, accept either `host` or `host:port`.
    // When the port is missing we default to the mTLS port the agent
    // listens on (1337 since wave-13, hard-coded in install-iceslab-node.sh;
    // was 8443 pre-2026-05-21). Without this, a fresh-out-of-the-box DNS
    // name like `node1.example.com` would hit 443 (since browsers default
    // that for `https://`), which is either closed (UFW only allows the
    // mTLS port) or a different service entirely (Caddy on the panel host
    // can be on the same domain). Result: cron healthcheck "unreachable"
    // with no clue why.
    const host = this.node.address.includes(':')
      ? this.node.address
      : `${this.node.address}:1337`;
    return `https://${host}${path}`;
  }

  private async request<TRes>(
    method: 'GET' | 'POST' | 'PUT',
    path: string,
    body?: unknown,
    opts: RequestOptions = {},
  ): Promise<TRes> {
    const agent = await getSharedAgent(this.mtlsOverride);
    const controller = new AbortController();
    const timer = setTimeout(
      () => controller.abort(),
      opts.timeoutMs ?? DEFAULT_TIMEOUT_MS,
    );

    try {
      const res = await fetch(this.buildUrl(path), {
        method,
        headers: body !== undefined ? { 'Content-Type': 'application/json' } : {},
        body: body !== undefined ? JSON.stringify(body) : undefined,
        dispatcher: agent,
        signal: controller.signal,
        redirect: opts.noRedirect ? 'error' : 'follow',
      });

      if (!res.ok) {
        const errBody = (await res.json().catch(() => null)) as NodeFailureBody | null;
        throw new NodeRequestError(
          `Node ${this.node.address} returned ${res.status}: ${errBody?.message ?? res.statusText}`,
          res.status,
          errBody,
        );
      }

      if (res.status === 204) return undefined as TRes;
      return (await res.json()) as TRes;
    } finally {
      clearTimeout(timer);
      // Test-mode override: per-call agent is short-lived, close it.
      // Production sharedAgent is process-scoped and stays open.
      if (this.mtlsOverride) {
        await agent.close();
      }
    }
  }

  /**
   * One request on a connection of its own, opened for it and closed after:
   * no pooled socket, no keep-alive. Returns what the node presented on THAT
   * handshake. With `expectFingerprint` the handshake itself is refused when
   * the node presents another leaf, so the request is never sent (A-124: the
   * confirm of a rotation has to come from a connection that saw the new pair,
   * and only then).
   */
  private async onFreshConnection<TRes>(
    method: 'GET' | 'POST',
    path: string,
    body?: unknown,
    expectFingerprint?: string,
  ): Promise<{ res: TRes; presented: PresentedCert }> {
    let presented: PresentedCert | null = null;
    const agent = new Agent({
      connect: {
        ...(await mtlsMaterial(this.mtlsOverride)),
        rejectUnauthorized: true,
        checkServerIdentity: (host: string, cert: PeerCertificate) => {
          const err = checkServerIdentity(host, cert);
          if (err) return err;
          presented = {
            fingerprint: plainFingerprint(cert.fingerprint256),
            subjectAltName: cert.subjectaltname ?? '',
            notAfter: new Date(cert.valid_to),
          };
          if (expectFingerprint && presented.fingerprint !== expectFingerprint) {
            return new Error(
              `node ${this.node.address} presented ${presented.fingerprint}, not the rotated ${expectFingerprint}`,
            );
          }
          return undefined;
        },
      },
      connections: 1,
      pipelining: 0,
    });
    const controller = new AbortController();
    const timer = setTimeout(() => controller.abort(), DEFAULT_TIMEOUT_MS);
    try {
      const res = await fetch(this.buildUrl(path), {
        method,
        headers: { connection: 'close', ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}) },
        body: body !== undefined ? JSON.stringify(body) : undefined,
        dispatcher: agent,
        signal: controller.signal,
      });
      if (!res.ok) {
        const errBody = (await res.json().catch(() => null)) as NodeErrorResponse | null;
        throw new NodeRequestError(
          `Node ${this.node.address} returned ${res.status}: ${errBody?.message ?? res.statusText}`,
          res.status,
          errBody,
        );
      }
      const parsed = (await res.json()) as TRes;
      if (!presented) throw new Error(`node ${this.node.address}: no certificate seen on the handshake`);
      return { res: parsed, presented };
    } finally {
      clearTimeout(timer);
      await agent.close();
    }
  }

  // ───── API methods ─────

  /** A-124: the leaf the node serves to a new handshake right now. */
  async presentedCert(): Promise<PresentedCert> {
    return (await this.onFreshConnection<HealthcheckResponse>('GET', '/healthz')).presented;
  }

  /**
   * A-124: hand the node a new server pair. ⚠ `keyPem` is the node's private
   * key: not logged, not kept, and not put into an error message.
   */
  async rotateCert(req: RotateCertRequest): Promise<RotateCertResponse> {
    return this.request<RotateCertResponse>('POST', '/rotateCert', req);
  }

  /** A-124: confirm a rotation, from a new connection that saw `fingerprint`. */
  async confirmCertOnFreshConnection(fingerprint: string): Promise<void> {
    await this.onFreshConnection<ConfirmCertResponse>('POST', '/rotateCert/confirm', { fingerprint }, fingerprint);
  }

  async addUser(req: AddUserRequest): Promise<void> {
    await this.request<void>('POST', '/addUser', req);
  }

  /**
   * A-112: many users in one request. An agent older than the route answers
   * 404 (NodeRequestError), which the caller takes as "send them one by one".
   * A longer timeout than one user: a user the cores do not hold yet costs a
   * live add or a restart on the node, and a batch is many of those.
   */
  async addUsers(req: AddUsersRequest): Promise<AddUsersResponse> {
    return this.request<AddUsersResponse>('POST', '/addUsers', req, { timeoutMs: ADD_USERS_TIMEOUT_MS });
  }

  async addConfirmedUsers(req: AddUsersRequest & ConfirmedRosterScope): Promise<AddUsersResponse> {
    return this.request<AddUsersResponse>('POST', '/v2/addConfirmedUsers', req, {
      timeoutMs: ADD_USERS_TIMEOUT_MS,
      noRedirect: true,
    });
  }

  async removeUser(req: RemoveUserRequest): Promise<void> {
    await this.request<void>('POST', '/removeUser', req);
  }

  async getStats(): Promise<GetStatsResponse> {
    return this.request<GetStatsResponse>('GET', '/stats');
  }

  async healthcheck(): Promise<HealthcheckResponse> {
    return this.request<HealthcheckResponse>('GET', '/healthz');
  }

  coreInstallHealth() {
    return this.request<unknown>('GET', '/healthz', undefined, { noRedirect: true, timeoutMs: 5000 });
  }
  coreInstallation(id: string) {
    return this.request<unknown>('GET', '/core-installations/' + id, undefined, { noRedirect: true, timeoutMs: 5000 });
  }
  submitCoreInstallation(id: string, envelope: { ticket: string; signature: string; certificate: string }) {
    return this.request<unknown>('PUT', '/core-installations/' + id, envelope, { noRedirect: true, timeoutMs: 10000 });
  }

  async getMetrics(): Promise<HostMetricsResponse> {
    return this.request<HostMetricsResponse>('GET', '/metrics', undefined, {
      // Metrics endpoint is local /proc reads, should be fast. Tight timeout
      // keeps the per-tick poller bounded if a node hangs.
      timeoutMs: 3_000,
    });
  }

  /** G4 probe-exposure: the node's ufw-allowed inbound ports. Read-only; the
   *  panel diffs them against the expected set. 404 on older agents -> caller
   *  treats it as "not checked". */
  async getUfwPorts(): Promise<UfwPortsResponse> {
    return this.request<UfwPortsResponse>('GET', '/ufwPorts', undefined, {
      timeoutMs: 5_000,
    });
  }

  /**
   * Push the FULL inbound set for this node. Idempotent: node-agent diffs
   * against current state and only restarts/reloads the underlying protocol
   * server if something actually changed. Empty array is valid (means "this
   * node has no inbounds yet"); the node-agent will tear down any active
   * listener it had.
   */
  async applyInbounds(req: ApplyInboundsRequest): Promise<ApplyInboundsResponse> {
    return this.request<ApplyInboundsResponse>('POST', '/applyInbounds', req, {
      // 120 s, not 30 (ARCH 26.10). The agent carries a push through on its
      // own once begun (server.go handleApplyInbounds: WithoutCancel, its own
      // pushTimeout of 5 min, one push at a time under pushMu), so a long wait
      // here holds no core. A short one only made a heavy push (a cascade
      // entry: xray -test, the chain, AWG tunnels, sing-box check, caddy
      // reload, ufw per port) read as a failure, and the retries restarted the
      // cores again. The agent logs "applyInbounds done in N ms" per push.
      timeoutMs: 120_000,
    });
  }

  /** A-265: whether the host's logs hold a previous agent's connection lines.
   *  The agent reads the journal through, hence the long timeout. 404 from
   *  an agent older than the route. */
  getLiveSessions() {
    return this.request<unknown>('GET', '/sessions', undefined, {timeoutMs:15_000});
  }

  restartSessionCore(body: {ticket: string; scope: string; engine: string; email: string; address: string}) {
    return this.request<{restarted: boolean}>('POST', '/sessions/restart', body, {timeoutMs: 20_000});
  }

  torrentObservations(recording: boolean) {
    return this.request<unknown>('POST', '/torrent-observations', {recording});
  }

  async getConnLog(): Promise<ConnLogTraceResponse> {
    return this.request<ConnLogTraceResponse>('GET', '/connLog', undefined, { timeoutMs: 60_000 });
  }

  /** A-265: clear the journal and syslog of them, the operator's choice. */
  async clearConnLog(): Promise<ConnLogClearResponse> {
    return this.request<ConnLogClearResponse>('POST', '/connLog/clear', {}, { timeoutMs: 120_000 });
  }

  /** Phase 9: the geo files the agent holds. 404 from an agent older than
   *  geo, which the caller reads as "send no geo". */
  async listAssets(): Promise<GeoAssetsResponse> {
    return this.request<GeoAssetsResponse>('GET', '/assets', undefined, { timeoutMs: 10_000 });
  }

  /**
   * Phase 9: lay one geo file out on the agent. The agent keeps nothing
   * unless the body hashes to `sha256` (422 ASSET_SHA_MISMATCH otherwise).
   * Raw bytes rather than JSON, so not through request().
   */
  async putAsset(name: string, bytes: Uint8Array, sha256: string): Promise<GeoFileDto> {
    const agent = await getSharedAgent(this.mtlsOverride);
    const controller = new AbortController();
    // Megabytes over a slow link: 23 MB at 60 KB/s is six minutes.
    const timer = setTimeout(() => controller.abort(), 600_000);
    try {
      const res = await fetch(this.buildUrl(`/assets/${encodeURIComponent(name)}`), {
        method: 'PUT',
        headers: { 'Content-Type': 'application/octet-stream', 'X-Content-Sha256': sha256 },
        body: bytes,
        dispatcher: agent,
        signal: controller.signal,
      });
      if (!res.ok) {
        const errBody = (await res.json().catch(() => null)) as NodeErrorResponse | null;
        throw new NodeRequestError(
          `Node ${this.node.address} refused ${name}: ${res.status} ${errBody?.message ?? res.statusText}`,
          res.status,
          errBody,
        );
      }
      return (await res.json()) as GeoFileDto;
    } finally {
      clearTimeout(timer);
      if (this.mtlsOverride) await agent.close();
    }
  }
}
