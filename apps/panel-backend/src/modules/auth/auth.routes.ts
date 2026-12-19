import { randomUUID } from 'node:crypto';
import QRCode from 'qrcode-svg';
import type { FastifyInstance, FastifyRequest, FastifyReply } from 'fastify';
import { endSessionsBefore, revokeToken } from './revoked-tokens.js';
import { requireAuth, requireSession } from './auth.hook.js';
import { findAdminById, setAdminPassword } from '../admin/admin.service.js';
import { ChangePasswordSchema, LoginSchema, RegisterSchema, TotpCodeSchema } from './auth.schemas.js';
import * as authService from './auth.service.js';
import * as twofa from './twofa.service.js';
import * as adminService from '../admin/admin.service.js';
import { mapAdminToPublic } from '../admin/admin.mapper.js';
import { notifyTelegramAsync, escapeMarkdown, redactIp, redactUsername } from '../../lib/notify/telegram-notify.js';
import { loginAttempts } from '../../lib/infra/metrics.js';
import { config } from '../../config.js';
import { prisma } from '../../prisma.js';
import { subscriptionLinkOrigin } from '../subscription/subscription.link.js';
import { audit } from '../audit/audit.hook.js';
import { signInTarget } from '../audit/audit.targets.js';
import { admitRefusedSignIn } from '../audit/login-cap.js';

/**
 * The auth cookie's attributes, one list for setting it and clearing it: a
 * browser keeps a cookie that a Set-Cookie with another path or domain was
 * meant to clear (A-038). No domain: the cookie is host-only, and so is the
 * clearing.
 */
const AUTH_COOKIE = 'iceslab_auth';
const authCookieOptions = () =>
  ({
    httpOnly: true,
    sameSite: 'strict',
    path: '/',
    // Wave-14 #6: was process.env.NODE_ENV. If config loads NODE_ENV
    // from .env but the actual process.env is empty (e.g. dotenv-only
    // setup with no shell-level export), this evaluated to false in
    // prod and the auth cookie shipped without Secure, JWT over
    // plain HTTP on MITM. Always read through config.
    secure: config.NODE_ENV === 'production',
  }) as const;

export async function authRoutes(app: FastifyInstance): Promise<void> {
  // GET /api/auth/status - public discovery: tells the frontend which auth
  // methods are enabled and whether bootstrap registration is still open.
  // Also returns the panel's public URL so the SPA can build full
  // subscription links (`<publicUrl>/sub/<token>`) for copy-paste, pre-
  // cycle #6 admins saw only the path `/sub/...` and had to mentally
  // prepend the domain. Now the UI displays the ready-to-paste URL.
  app.get('/api/auth/status', async () => {
    const adminCount = await adminService.countAdmins();
    return {
      authentication: {
        password: { enabled: true },
      },
      registration: {
        enabled: adminCount === 0,
      },
      panel: {
        // Origin the SPA prepends to a token for the copy-paste link. Client
        // facing, so it follows a subscription-domain split rather than the
        // panel's own address, and the host the operator set in the panel
        // first (A-171, 22.10): it was the environment's alone, and the link
        // copied from the users list kept the old domain after the move.
        publicUrl: await subscriptionLinkOrigin(),
        // Subscription path prefix. Default `/sub`, admin can override
        // via SUBSCRIPTION_PATH_PREFIX env to mask the Iceslab
        // signature (e.g. `/v` or `/get`). Always starts with `/`.
        subscriptionPathPrefix: config.SUBSCRIPTION_PATH_PREFIX,
      },
    };
  });

  // POST /api/auth/login: strict rate limit (anti-brute-force)
  app.post(
    '/api/auth/login',
    {
      config: {
        rateLimit: {
          max: 5,
          timeWindow: '1 minute',
        },
      },
    },
    async (request, reply) => {
      const input = LoginSchema.parse(request.body);
      const peerIp = request.ip;
      // The audit log (wave 2, decision 27.10): the network, never the
      // address, the same mask the Telegram notice below sends. request.ip,
      // so behind a proxy the panel does not trust (TRUST_PROXY_HOPS) it is
      // the proxy's network.
      const network = redactIp(peerIp);
      const anonymous = { kind: 'anonymous', id: null, label: 'anonymous' } as const;
      try {
        const admin = await authService.login(input, peerIp);
        const self = { kind: 'admin', id: admin.id, label: admin.username } as const;
        audit(request, {
          action: 'auth.login',
          actor: self,
          target: self,
          detail: { twoFactor: admin.totpEnabled },
          sourceNetwork: network,
        });
        const token = await reply.jwtSign({
          sub: admin.id,
          role: admin.role,
          // A-038: what sign-out revokes.
          jti: randomUUID(),
          // A-039: what a password change compares, to the ms.
          iatMs: Date.now(),
        });
        // Slice 37 - also drop a same-origin cookie so server-rendered admin
        // tooling (Bull-board at /admin/queues) inherits the session without
        // requiring the SPA to manually copy localStorage to a header.
        // HttpOnly + SameSite=Strict, cookie is unreadable to JS and only
        // travels with first-party requests, so XSS can't exfil it and
        // CSRF can't ride it cross-site.
        reply.setCookie(AUTH_COOKIE, token, {
          ...authCookieOptions(),
          maxAge: 60 * 60 * 24, // 24h, matches default JWT_EXPIRES_IN.
        });
        if (config.TELEGRAM_NOTIFY_LOGIN_EVENTS) {
          notifyTelegramAsync(
            `🔓 *Admin login*\nuser: \`${escapeMarkdown(redactUsername(admin.username))}\`\nip: \`${escapeMarkdown(redactIp(peerIp))}\``,
          );
        }
        loginAttempts.inc({ result: 'ok' });
        return reply.send({
          admin: mapAdminToPublic(admin),
          token,
        });
      } catch (err) {
        if (err instanceof authService.AccountLockedError) {
          // 429 + Retry-After is the canonical lockout response. Body
          // discloses retryAfter so a friendly UI can countdown, but the
          // 401 vs 429 distinction also tells legit users they aren't
          // typing the wrong password, they're racing a stale lockout.
          loginAttempts.inc({ result: 'locked' });
          if (config.TELEGRAM_NOTIFY_LOGIN_EVENTS) {
            notifyTelegramAsync(
              `🔒 *Login locked out*\nuser: \`${escapeMarkdown(redactUsername(input.username))}\`\nip: \`${escapeMarkdown(redactIp(peerIp))}\`\nretry in: ${err.retryAfterSeconds}s`,
            );
          }
          reply.header('Retry-After', err.retryAfterSeconds.toString());
          return reply.code(429).send({
            error: 'ACCOUNT_LOCKED',
            message: err.message,
            retryAfterSeconds: err.retryAfterSeconds,
          });
        }
        // A refusal is written with no actor (nobody signed in) and the
        // account it was made against. The 429s while a lock holds are not
        // written: the refusal that locked it says so, and a flood of them
        // would bury it. TOTP_REQUIRED is a step, not an outcome. A refusal
        // that did not lock is written up to the hour's cap (A-288,
        // audit/login-cap.ts), past it counted into a summary row; one that
        // locked is always written.
        if (
          (err instanceof authService.InvalidCredentialsError || err instanceof authService.InvalidTotpError) &&
          (err.locked || (await admitRefusedSignIn(network)))
        ) {
          audit(request, {
            action: 'auth.login',
            actor: anonymous,
            target: await signInTarget(input.username),
            detail: {
              twoFactor: err instanceof authService.InvalidTotpError,
              ...(err.locked ? { locked: true as const } : {}),
            },
            sourceNetwork: network,
          });
        }
        if (err instanceof authService.InvalidCredentialsError) {
          loginAttempts.inc({ result: 'invalid' });
          return reply.code(401).send({
            error: 'INVALID_CREDENTIALS',
            message: err.message,
          });
        }
        // K8 - password was correct but 2FA is on and no code was sent yet.
        // 401 with a flag so the SPA shows the code field (not a hard fail).
        if (err instanceof authService.TotpRequiredError) {
          return reply.code(401).send({
            error: 'TOTP_REQUIRED',
            message: err.message,
            requires2fa: true,
          });
        }
        if (err instanceof authService.InvalidTotpError) {
          loginAttempts.inc({ result: 'invalid' });
          return reply.code(401).send({
            error: 'INVALID_TOTP',
            message: err.message,
            requires2fa: true,
          });
        }
        throw err;
      }
    },
  );

  // POST /api/auth/logout (A-038): the session's token, from the Bearer
  // header or the cookie, is revoked until its expiry, so a copy of it is
  // refused from now on (requireAuth); the cookie is cleared with the
  // attributes it was set with. No auth: a signed-out or expired session has
  // to be able to clear its cookie too, and an invalid token has nothing to
  // revoke. Redis not answering fails the sign-out (500): a 204 would tell
  // the operator the copy is dead while it is not.
  app.post('/api/auth/logout', async (request, reply) => {
    // Both places, not the first found: the SPA sends the header and the
    // browser the cookie, and after a re-login in another tab they can differ.
    const bearer = /^Bearer\s+(\S+)$/i.exec(request.headers.authorization ?? '')?.[1];
    for (const token of new Set([bearer, request.cookies[AUTH_COOKIE]])) {
      if (!token) continue;
      let verified: { jti?: unknown; exp?: unknown };
      try {
        verified = app.jwt.verify(token);
      } catch {
        continue; // expired, foreign or an API token: nothing to revoke
      }
      if (typeof verified.jti === 'string' && typeof verified.exp === 'number') {
        await revokeToken(verified.jti, verified.exp);
      }
    }
    reply.clearCookie(AUTH_COOKIE, authCookieOptions());
    return reply.code(204).send();
  });

  // POST /api/auth/register: bootstrap only (no admins exist) + strict rate limit
  app.post(
    '/api/auth/register',
    {
      config: {
        rateLimit: {
          max: 3,
          timeWindow: '5 minutes',
        },
      },
    },
    async (request, reply) => {
      const input = RegisterSchema.parse(request.body);
      try {
        const admin = await adminService.bootstrapFirstAdmin(input);
        // The first admin, by themselves. A refusal (registration closed) is
        // not written: there is no account and nobody to name.
        const self = { kind: 'admin', id: admin.id, label: admin.username } as const;
        audit(request, { action: 'admin.register', actor: self, target: self });
        return reply.code(201).send(admin);
      } catch (err) {
        if (err instanceof adminService.RegistrationDisabledError) {
          return reply.code(403).send({
            error: 'REGISTRATION_DISABLED',
            message: err.message,
          });
        }
        if (err instanceof adminService.AdminAlreadyExistsError) {
          return reply.code(409).send({
            error: 'CONFLICT',
            message: err.message,
          });
        }
        throw err;
      }
    },
  );

  // GET /api/auth/me - protected: returns current admin from JWT
  app.get(
    '/api/auth/me',
    { onRequest: [requireAuth] },
    async (request: FastifyRequest, reply: FastifyReply) => {
      const admin = await findAdminById(request.admin!.id);
      if (!admin) {
        return reply.code(404).send({ error: 'NOT_FOUND', message: 'Admin not found' });
      }
      const account = mapAdminToPublic(admin);
      if (request.apiToken) return reply.send(account);
      try {
        const login = await prisma.adminAuditEvent.findFirst({
          where: { action: 'auth.login', outcome: 'ok', actorKind: 'admin', actorId: admin.id, targetKind: 'admin', targetId: admin.id },
          orderBy: { at: 'desc' },
          select: { at: true },
        });
        return reply.send({ ...account, lastSuccessfulLoginAt: login?.at.toISOString() ?? null });
      } catch (err) {
        request.log.warn({ err }, 'Could not read the last successful sign-in');
        return reply.send(account);
      }
    },
  );

  // ───── K8: 2FA (TOTP) management, all protected ─────

  // A-123: a session only, never an API token (requireSession says why).
  const sessionAuth = { onRequest: [requireAuth, requireSession] };

  // The admin whose second factor changes, who is also the one changing it.
  // setup is not written: a pending secret changes nothing until enable.
  const selfTarget = async (id: string) => {
    const admin = await findAdminById(id);
    return { kind: 'admin', id, label: admin?.username ?? 'deleted admin' } as const;
  };

  // Map twofa service errors to HTTP. Shared by enable/disable/setup.
  //
  // A wrong code here is 400, not 401 (A-169, 22.10): the admin is signed in
  // and only mistyped a digit, and the panel reads any 401 as an expired
  // session, so a typo while enabling 2FA signed them out and lost the setup.
  // The login route keeps 401 for its wrong code: there is no session yet.
  function twofaError(reply: FastifyReply, err: unknown): FastifyReply | null {
    if (err instanceof twofa.TotpBadCodeError) {
      return reply.code(400).send({ error: 'INVALID_TOTP', message: err.message });
    }
    // Too many wrong codes (A-123): the login's lockout answer, word for word.
    if (err instanceof authService.AccountLockedError) {
      reply.header('Retry-After', err.retryAfterSeconds.toString());
      return reply.code(429).send({
        error: 'ACCOUNT_LOCKED',
        message: err.message,
        retryAfterSeconds: err.retryAfterSeconds,
      });
    }
    if (err instanceof twofa.TotpAlreadyEnabledError) {
      return reply.code(409).send({ error: 'CONFLICT', message: err.message });
    }
    if (err instanceof twofa.TotpNotSetupError) {
      return reply.code(409).send({ error: 'NOT_SETUP', message: err.message });
    }
    return null;
  }

  app.get(
    '/api/auth/2fa/status',
    sessionAuth,
    async (request, reply) => reply.send(await twofa.getTotpStatus(request.admin!.id)),
  );

  // Generate a pending secret + otpauth URI for QR enrollment. Not enforced
  // until /enable confirms a code.
  app.post(
    '/api/auth/2fa/setup',
    sessionAuth,
    async (request, reply) => {
      try {
        const setup = await twofa.setupTotp(request.admin!.id);
        const svg = new QRCode({content:setup.uri, padding:4, width:124, height:124, join:true}).svg();
        return reply.header('Cache-Control', 'no-store').send({...setup, qr: Buffer.from(svg).toString('base64')});
      } catch (err) {
        return twofaError(reply, err) ?? Promise.reject(err);
      }
    },
  );

  app.post(
    '/api/auth/2fa/enable',
    sessionAuth,
    async (request, reply) => {
      const { code } = TotpCodeSchema.parse(request.body);
      audit(request, { action: 'admin.2fa.enable', target: await selfTarget(request.admin!.id) });
      try {
        await twofa.enableTotp(request.admin!.id, code);
        return reply.send({ ok: true, enabled: true });
      } catch (err) {
        return twofaError(reply, err) ?? Promise.reject(err);
      }
    },
  );

  app.post(
    '/api/auth/2fa/disable',
    sessionAuth,
    async (request, reply) => {
      const { code } = TotpCodeSchema.parse(request.body);
      audit(request, { action: 'admin.2fa.disable', target: await selfTarget(request.admin!.id) });
      try {
        await twofa.disableTotp(request.admin!.id, code);
        return reply.send({ ok: true, enabled: false });
      } catch (err) {
        return twofaError(reply, err) ?? Promise.reject(err);
      }
    },
  );

  // PUT /api/auth/password (A-039): the admin's own password. A session only,
  // as 2FA. Refusals are 403 and not 401: the panel reads a 401 as a session
  // gone and would sign the admin out mid-typing. On success every session of
  // this admin issued until now ends, this one too (204, cookie cleared): a
  // password changed because it leaked must not leave the session that used
  // it alive, and the SPA takes the admin to sign-in.
  app.put(
    '/api/auth/password',
    { ...sessionAuth, config: { rateLimit: { max: 5, timeWindow: '1 minute' } } },
    async (request, reply) => {
      const input = ChangePasswordSchema.parse(request.body);
      const admin = await findAdminById(request.admin!.id);
      if (!admin) return reply.code(401).send({ error: 'UNAUTHORIZED', message: 'Admin no longer exists' });
      audit(request, { action: 'admin.password.change', target: { kind: 'admin', id: admin.id, label: admin.username } });
      try {
        await authService.checkPasswordChange(admin, input, request.ip);
      } catch (err) {
        if (err instanceof authService.AccountLockedError) {
          reply.header('Retry-After', err.retryAfterSeconds.toString());
          return reply.code(429).send({
            error: 'ACCOUNT_LOCKED',
            message: err.message,
            retryAfterSeconds: err.retryAfterSeconds,
          });
        }
        if (err instanceof authService.InvalidCurrentPasswordError) {
          return reply.code(403).send({ error: 'INVALID_CURRENT_PASSWORD', message: err.message });
        }
        if (err instanceof authService.TotpRequiredError) {
          return reply.code(403).send({ error: 'TOTP_REQUIRED', message: err.message, requires2fa: true });
        }
        if (err instanceof authService.InvalidTotpError) {
          return reply.code(403).send({ error: 'INVALID_TOTP', message: err.message });
        }
        if (err instanceof authService.PasswordUnchangedError) {
          return reply.code(400).send({ error: 'PASSWORD_UNCHANGED', message: err.message });
        }
        throw err;
      }
      // Sessions first, then the hash (checkPasswordChange says why). The
      // mark lives as long as a token does (JWT_EXPIRES_IN, read off this
      // one), so it outlives every session it can refuse.
      const { iat, exp } = request.user;
      await endSessionsBefore(admin.id, Date.now(), exp - iat + 60);
      await setAdminPassword(admin.id, input.newPassword);
      reply.clearCookie(AUTH_COOKIE, authCookieOptions());
      return reply.code(204).send();
    },
  );
}
