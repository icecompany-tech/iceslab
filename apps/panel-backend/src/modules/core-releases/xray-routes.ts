import { z } from 'zod';
import type { FastifyInstance, FastifyRequest, onRequestHookHandler } from 'fastify';
import {
  archSchema,
  changeVisibility,
  policyInput,
  setDefault,
  versionSchema,
  visibilitySchema,
  managedCatalog,
  managedChoices,
  wizardChoices,
} from './xray-catalog.js';
import { downloadInput, downloadManaged, retryManaged, scanManaged, setManagedSource, managedUpstream } from './xray-import.js';
import { adapterSchema, isManagedAdapter } from './managed-adapters.js';

type RouteAuth = { onRequest: onRequestHookHandler[] };

export function registerManagedRoutes(app: FastifyInstance, auth: RouteAuth, session: RouteAuth) {
  const root = '/api/core-releases/:catalogId';
  const id = (request: FastifyRequest) =>
    z.object({ catalogId: z.union([adapterSchema, z.uuid()]) }).parse(request.params).catalogId;
  app.get(root, auth, (req) => managedCatalog(id(req)));
  app.get(root + '/choices', session, (req) => {
    const { arch, includeSources } = z.object({
      arch: archSchema.optional(),
      includeSources: z.enum(['true', 'false']).optional(),
    }).parse(req.query);
    const catalogId = id(req);
    return isManagedAdapter(catalogId) && includeSources === 'true'
      ? wizardChoices(catalogId, arch)
      : managedChoices(catalogId, arch);
  });
  app.get(root + '/upstream', auth, (req) => managedUpstream(id(req)));
  app.post(root + '/download', auth, async (req) => {
    const catalogId = id(req);
    const importResult = await downloadManaged(catalogId, downloadInput.parse(req.body));
    return { ...(await managedCatalog(catalogId)), importResult };
  });
  app.post(root + '/retry', auth, async (req) => {
    const { version, arch } = z.object({ version: versionSchema, arch: archSchema }).parse(req.body);
    const catalogId = id(req);
    await retryManaged(catalogId, version, arch);
    return managedCatalog(catalogId);
  });
  app.put(root + '/source', auth, async (req) => {
    const catalogId = id(req);
    await setManagedSource(catalogId, policyInput.parse(req.body));
    return managedCatalog(catalogId);
  });
  app.post(root + '/scan', auth, async (req) => {
    const catalogId = id(req);
    await scanManaged(catalogId, true);
    return managedCatalog(catalogId);
  });
  app.put(root + '/visibility', auth, async (req) => {
    const { version, visibility } = z
      .object({ version: versionSchema, visibility: visibilitySchema })
      .parse(req.body);
    const catalogId = id(req);
    await changeVisibility(catalogId, version, visibility);
    return managedCatalog(catalogId);
  });
  app.put(root + '/recommendation', auth, async (req) => {
    const { version } = z.object({ version: versionSchema }).parse(req.body);
    const catalogId = id(req);
    await setDefault(catalogId, version);
    return managedCatalog(catalogId);
  });
}
