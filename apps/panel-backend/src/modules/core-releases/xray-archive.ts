import { createHash } from 'node:crypto';
import { crc32 } from 'node:zlib';
import { fromBufferPromise } from 'yauzl';
import { CORE_VERSIONS, type CoreArch } from '@iceslab/shared';
import { CatalogError, Digest, ensure, MAX_FILE } from './catalog.js';

export const xrayFile = (arch: CoreArch) => CORE_VERSIONS.xray.releases[0]!.assets![arch]!.file;

// Inspect the zip in memory. The node receives the original, checksum-bound archive.
export async function verifyXrayZip(bytes: Uint8Array, sha: string, arch: CoreArch) {
  ensure(bytes.length > 0 && bytes.length <= MAX_FILE, 'FILE_SIZE');
  ensure(
    Digest.safeParse(sha).success && createHash('sha256').update(bytes).digest('hex') === sha,
    'CHECKSUM_MISMATCH',
  );
  const archive = await fromBufferPromise(Buffer.from(bytes.buffer, bytes.byteOffset, bytes.byteLength), {
    strictFileNames: true,
  }).catch(() => {
    throw new CatalogError(400, 'INVALID_ZIP');
  });
  const names = new Set<string>();
  let total = 0;
  let hasBinary = false;
  try {
    for await (const entry of archive.eachEntry()) {
      const name = entry.fileName.replace(/^\.\//, '');
      const kind = (entry.externalFileAttributes >>> 16) & 0xf000;
      ensure(
        !names.has(name) &&
          names.size < 256 &&
          !entry.isEncrypted() &&
          !/[\p{Cc}:\\]/u.test(name) &&
          !name.startsWith('/') &&
          !name.split('/').some((p) => p === '.' || p === '..') &&
          [0, 0x4000, 0x8000].includes(kind),
        'INVALID_ZIP',
      );
      names.add(name);
      total += entry.uncompressedSize;
      ensure(total <= 256 * 1024 * 1024, 'ARCHIVE_TOO_LARGE');
      if (name.endsWith('/')) {
        ensure(entry.uncompressedSize === 0, 'INVALID_ZIP');
        continue;
      }
      const stream = await archive.openReadStreamPromise(entry);
      const header = Buffer.alloc(20);
      let size = 0;
      let crc = 0;
      for await (const raw of stream) {
        const chunk = Buffer.from(raw as Uint8Array);
        if (size < header.length) chunk.copy(header, size, 0, header.length - size);
        size += chunk.length;
        ensure(size <= entry.uncompressedSize, 'INVALID_ZIP');
        crc = crc32(chunk, crc);
      }
      ensure(size === entry.uncompressedSize && crc === entry.crc32, 'INVALID_ZIP');
      if (name !== 'xray') continue;
      ensure(size >= 52, 'WRONG_BINARY_ARCH');
      ensure(
        header.readUInt32BE(0) === 0x7f454c46 &&
          header[5] === 1 &&
          header[4] === (arch === 'armv7' ? 1 : 2) &&
          [2, 3].includes(header.readUInt16LE(16)) &&
          header.readUInt16LE(18) === { amd64: 62, arm64: 183, armv7: 40 }[arch],
        'WRONG_BINARY_ARCH',
      );
      hasBinary = true;
    }
    ensure(hasBinary, 'XRAY_BINARY_MISSING');
  } catch (error) {
    if (error instanceof CatalogError) throw error;
    throw new CatalogError(400, 'INVALID_ZIP');
  } finally {
    archive.close();
  }
}
