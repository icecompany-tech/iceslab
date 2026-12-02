import { z } from 'zod';
import type { FastifyInstance, FastifyRequest, onRequestHookHandler } from 'fastify';
import { requireAuth } from '../auth/auth.hook.js';
import {
  archSchema,
  archesSchema,
  changeXrayVisibility,
  policyInput,
  setXrayDefault,
  versionSchema,
  visibilitySchema,
  xrayCatalog,
  xrayChoices,
} from './xray-catalog.js';
import { downloadXray, retryXray, scanXray, setXraySource, tagSchema, xrayUpstream } from './xray-import.js';

export function registerXrayRoutes(app: FastifyInstance, auth: { onRequest: onRequestHookHandler[] }) {
  const root = '/api/core-releases/:catalogId';
  const id = (request: FastifyRequest) =>
    z.object({ catalogId: z.union([z.literal('xray'), z.uuid()]) }).parse(request.params).catalogId;
  app.get(root, auth, (req) => xrayCatalog(id(req)));
  app.get(root + '/choices', { onRequest: [requireAuth] }, (req) => {
    const { arch } = z.object({ arch: archSchema.optional() }).parse(req.query);
    return xrayChoices(id(req), arch);
  });
  app.get(root + '/upstream', auth, (req) => xrayUpstream(id(req)));
  app.post(root + '/download', auth, async (req) => {
    const { tag, arches, visibility } = z
      .object({ tag: tagSchema, arches: archesSchema, visibility: visibilitySchema })
      .parse(req.body);
    const catalogId = id(req);
    await downloadXray(catalogId, tag, arches, visibility);
    return xrayCatalog(catalogId);
  });
  app.post(root + '/retry', auth, async (req) => {
    const { version, arch } = z.object({ version: versionSchema, arch: archSchema }).parse(req.body);
    const catalogId = id(req);
    await retryXray(catalogId, version, arch);
    return xrayCatalog(catalogId);
  });
  app.put(root + '/source', auth, async (req) => {
    const catalogId = id(req);
    await setXraySource(catalogId, policyInput.parse(req.body));
    return xrayCatalog(catalogId);
  });
  app.post(root + '/scan', auth, async (req) => {
    const catalogId = id(req);
    await scanXray(catalogId, true);
    return xrayCatalog(catalogId);
  });
  app.put(root + '/visibility', auth, async (req) => {
    const { version, visibility } = z
      .object({ version: versionSchema, visibility: visibilitySchema })
      .parse(req.body);
    const catalogId = id(req);
    await changeXrayVisibility(catalogId, version, visibility);
    return xrayCatalog(catalogId);
  });
  app.put(root + '/recommendation', auth, async (req) => {
    const { version } = z.object({ version: versionSchema }).parse(req.body);
    const catalogId = id(req);
    await setXrayDefault(catalogId, version);
    return xrayCatalog(catalogId);
  });
}
