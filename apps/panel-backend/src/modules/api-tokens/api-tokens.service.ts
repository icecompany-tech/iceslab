import { createHash, randomBytes } from 'node:crypto';
import { prisma } from '../../prisma.js';
import { Prisma } from '../../generated/prisma/client.js';
import { readOperations } from '../auth/operations.js';

const TOKEN_PREFIX = 'icp_';

export interface PublicApiTokenDto {
  id: string;
  name: string;
  scopes: string[];
  operations: string[] | null;
  revision: number;
  lastUsedAt: string | null;
  createdAt: string;
}

export class ApiTokenNotFoundError extends Error {
  constructor(public id: string) {
    super(`API token ${id} not found`);
    this.name = 'ApiTokenNotFoundError';
  }
}

export class ApiTokenNameTakenError extends Error {
  constructor(public name: string) {
    super(`API token "${name}" already exists`);
    this.name = 'ApiTokenNameTakenError';
  }
}

export class TokenConflictError extends Error {
  constructor(public currentRevision: number) {
    super('The token has been changed since it was opened');
  }
}

const publicFields = {
  id: true, name: true, scopes: true, operations: true,
  revision: true, lastUsedAt: true, createdAt: true,
} as const;

async function checkName(tx: Prisma.TransactionClient, name: string, except?: string) {
  // Historical installations can already contain duplicate names. Serialize
  // new assignments without imposing a unique index on those existing rows.
  await tx.$executeRaw`SELECT pg_advisory_xact_lock(1379012, hashtext(${name}))`;
  const taken = await tx.apiToken.findFirst({ where: { name, ...(except && { id: { not: except } }) }, select: { id: true } });
  if (taken) throw new ApiTokenNameTakenError(name);
}

function hashToken(plaintext: string): string {
  return createHash('sha256').update(plaintext).digest('hex');
}

function mapToken(t: {
  id: string;
  name: string;
  scopes: unknown;
  operations: unknown;
  revision: number;
  lastUsedAt: Date | null;
  createdAt: Date;
}): PublicApiTokenDto {
  return {
    id: t.id,
    name: t.name,
    scopes: Array.isArray(t.scopes) ? (t.scopes as string[]) : [],
    operations: readOperations(t.operations),
    revision: t.revision,
    lastUsedAt: t.lastUsedAt ? t.lastUsedAt.toISOString() : null,
    createdAt: t.createdAt.toISOString(),
  };
}

/**
 * Create a new API token. Returns the plaintext token ONCE, admin must
 * copy it now, the panel never shows it again (only the SHA-256 hash is
 * stored). Subsequent reads return everything except the secret.
 */
export async function createToken(
  name: string,
  scopes: string[] = [],
  createdByAdminId: string | null = null,
  operations: string[] | null = null,
): Promise<{ token: PublicApiTokenDto; plaintext: string }> {
  const plaintext = `${TOKEN_PREFIX}${randomBytes(32).toString('base64url')}`;
  const tokenHash = hashToken(plaintext);

  const row = await prisma.$transaction(async (tx) => {
    await checkName(tx, name);
    return tx.apiToken.create({
      data: { name, tokenHash, scopes, createdByAdminId, operations: operations ?? Prisma.DbNull },
      select: publicFields,
    });
  });
  return { token: mapToken(row), plaintext };
}

export async function listTokens(): Promise<PublicApiTokenDto[]> {
  const rows = await prisma.apiToken.findMany({
    orderBy: { createdAt: 'desc' },
    select: publicFields,
  });
  return rows.map(mapToken);
}

export async function getToken(id: string): Promise<PublicApiTokenDto | null> {
  const row = await prisma.apiToken.findUnique({ where: { id }, select: publicFields });
  return row && mapToken(row);
}

interface TokenChanges {
  expectedRevision: number;
  name?: string;
  scopes?: string[];
  operations?: string[] | null;
}

export async function updateToken(id: string, input: TokenChanges): Promise<PublicApiTokenDto> {
  return prisma.$transaction(async (tx) => {
    const row = await tx.apiToken.findUnique({ where: { id }, select: { name: true, revision: true } });
    if (!row) throw new ApiTokenNotFoundError(id);
    if (row.revision !== input.expectedRevision) throw new TokenConflictError(row.revision);
    if (input.name !== undefined && input.name !== row.name) await checkName(tx, input.name, id);
    const [updated] = await tx.apiToken.updateManyAndReturn({
      where: { id, revision: input.expectedRevision },
      data: {
        name: input.name,
        scopes: input.scopes,
        operations: input.operations === null ? Prisma.DbNull : input.operations,
        revision: { increment: 1 },
      },
      select: publicFields,
    });
    if (updated) return mapToken(updated);
    const latest = await tx.apiToken.findUnique({ where: { id }, select: { revision: true } });
    if (!latest) throw new ApiTokenNotFoundError(id);
    throw new TokenConflictError(latest.revision);
  });
}

export async function deleteToken(id: string): Promise<void> {
  const existing = await prisma.apiToken.findUnique({ where: { id } });
  if (!existing) throw new ApiTokenNotFoundError(id);
  await prisma.apiToken.delete({ where: { id } });
}
