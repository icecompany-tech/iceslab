// Read-only monitoring preset. Match declared templates, never raw URLs.
// The process-wide Prometheus endpoint has its own existing access rules.
export const monitoringOperations = [
  'GET /api/dashboard/overview',
  'GET /api/dashboard/traffic-series',
  'GET /api/dashboard/http-stats',
  'GET /api/system/version',
] as const;

/**
 * Reviewed operator-selectable HTTP operations. Routes that return credentials,
 * public callbacks, and session-only routes do not belong here. The HTTP tests
 * resolve every entry against the production Fastify router.
 */
export const selectableOperations: ReadonlySet<string> = new Set([
  ...monitoringOperations,
  'GET /api/users/tags',
  'GET /api/users/:id/usage',
  'GET /api/users/:id/delivery',
  'GET /api/users/:userId/hwid-devices',
  'DELETE /api/users/:id',
  'DELETE /api/hwid-devices/:id',
  'GET /api/squads',
  'GET /api/squads/:id',
  'POST /api/squads',
  'PUT /api/squads/reorder',
  'PUT /api/squads/:id',
  'DELETE /api/squads/:id',
  'GET /api/nodes',
  'GET /api/nodes/:id',
  'GET /api/nodes/:id/sync-status',
  'GET /api/nodes/:id/policy-drawing',
  'GET /api/nodes/:id/exposure',
  'PUT /api/nodes/:id',
  'DELETE /api/nodes/:id',
  'GET /api/profiles/:id/key-impact',
  'GET /api/profiles/:id/formats',
  'DELETE /api/profiles/:id',
  'GET /api/bindings/next-free-port',
  'DELETE /api/bindings/:id',
  'GET /api/hosts/:id/freshness',
  'PUT /api/hosts/reorder',
  'DELETE /api/hosts/:id',
  'GET /api/cascades/:id/status',
  'DELETE /api/cascades/:id',
  'GET /api/srr',
  'POST /api/srr',
  'PUT /api/srr/reorder',
  'PUT /api/srr/:id',
  'DELETE /api/srr/:id',
  'DELETE /api/subscription-templates/:id',
  'GET /api/node-policies',
  'GET /api/node-policies/:id',
  'DELETE /api/node-policies/:id',
  'GET /api/route-policies',
  'DELETE /api/route-policies/:id',
  'GET /api/routing-presets',
  'DELETE /api/routing-presets/:id',
  'DELETE /api/named-outbounds/:id',
  'GET /api/geo-sets/:id/tags',
  'DELETE /api/geo-sets/:id',
  'DELETE /api/rule-sets/:id',
  'GET /api/regions',
  'POST /api/regions',
  'PUT /api/regions/:id',
  'DELETE /api/regions/:id',
  'DELETE /api/recipes/mine/:id',
  'GET /api/queues',
  'GET /api/queues/:name/jobs',
]);

/** Only a SQL NULL denotes no additional restriction. Malformed data fails closed. */
export function readOperations(value: unknown): string[] | null {
  if (value === null) return null;
  return Array.isArray(value) && value.every((item) => typeof item === 'string') ? value : [];
}

export function isMonitoringRead(method: string, path: string | undefined) {
  return (method === 'GET' || method === 'HEAD') && monitoringOperations.some(operation => operation === 'GET ' + path);
}
