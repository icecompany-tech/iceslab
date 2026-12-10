import { CORE_ARCHES, CORE_VERSIONS, type CoreArch } from '@iceslab/shared';
import { z } from 'zod';

export const adapterSchema = z.enum(['xray', 'singbox', 'mieru', 'mtproto']);
export type ManagedAdapter = z.infer<typeof adapterSchema>;
export const isManagedAdapter = (id: string): id is ManagedAdapter => Object.hasOwn(adapterSchema.enum, id);

export function managedComponent(adapter: ManagedAdapter) {
  if (adapter === 'mieru') return 'mita';
  if (adapter === 'mtproto') return 'mtg';
  return adapter;
}

export function managedArches(adapter: ManagedAdapter): readonly CoreArch[] {
  return adapter === 'mieru' ? ['amd64', 'arm64'] : CORE_ARCHES;
}

export const primarySources = {
  mtproto: { name: 'MTProto (mtg)', repository: '9seconds/mtg' },
  mieru: { name: 'Mieru', repository: 'enfein/mieru' },
  xray: { name: 'Xray', repository: 'XTLS/Xray-core' },
  singbox: { name: 'sing-box', repository: CORE_VERSIONS.singbox.releases[0]!.repo! },
} as const;

export function releaseVersion(adapter: ManagedAdapter, tag: string) {
  // Upstream mtg and mita publish versioned server packages under v-prefixed tags.
  if ((adapter === 'mtproto' || adapter === 'mieru') && !tag.startsWith('v')) return '';
  return adapter === 'singbox' ? tag.replace(/^(?:core-singbox-v|v)/, '') : tag.replace(/^v/, '');
}

export function archiveNames(adapter: ManagedAdapter, version: string, arch: CoreArch) {
  if (adapter === 'mieru')
    return managedArches(adapter).includes(arch) ? ['mita_' + version + '_' + arch + '.deb'] : [];
  if (adapter === 'mtproto') return ['mtg-' + version + '-linux-' + arch + '.tar.gz'];
  if (adapter === 'xray') return [CORE_VERSIONS.xray.releases[0]!.assets![arch]!.file];
  return [
    'sing-box-' + version + '-iceslab-linux-' + arch + '.tar.gz',
    'sing-box-' + version + '-linux-' + arch + '.tar.gz',
  ];
}
