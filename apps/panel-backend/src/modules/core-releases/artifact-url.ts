import { CatalogError } from './catalog-error.js';

const repositoryPath = /^[a-z0-9][a-z0-9-]*\/[a-z0-9][a-z0-9._-]*$/i;
const tagPath = /^[a-z0-9][a-z0-9._+-]*(?:\/[a-z0-9][a-z0-9._+-]*)*$/i;
const filename = /^[a-z0-9][a-z0-9._+-]{0,127}$/i;

export function githubAssetUrl(repository: string, tag: string, file: string): string {
  if (repository.length > 165 || !repositoryPath.test(repository) || tag.length > 255 || !tagPath.test(tag) || !filename.test(file))
    throw new CatalogError(400, 'ARTIFACT_URL_INVALID');
  return 'https://github.com/' + repository + '/releases/download/' + encodeURIComponent(tag) + '/' + file;
}

export function validateAssetUrl(value: string): string {
  const match = /^https:\/\/github\.com\/([^/?#]+\/[^/?#]+)\/releases\/download\/([^?#]+)\/([^/?#]+)$/i.exec(value);
  if (!match || value.length > 2048 || /[\s\\]/.test(value)) throw new CatalogError(400, 'ARTIFACT_URL_INVALID');
  try {
    return githubAssetUrl(match[1]!, decodeURIComponent(match[2]!), decodeURIComponent(match[3]!));
  } catch (error) {
    if (error instanceof URIError) throw new CatalogError(400, 'ARTIFACT_URL_INVALID');
    throw error;
  }
}
