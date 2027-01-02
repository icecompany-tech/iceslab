// Reference files for the operator dry run. The three peers are synthetic.
import { mkdirSync, writeFileSync } from 'node:fs';
import { isAbsolute, join } from 'node:path';
import { pathToFileURL } from 'node:url';
import { DEFAULT_TEMPLATE_BODIES } from '../../../../../packages/shared/src/templates.defaults.js';
const archiveRoot = process.env.ICESLAB_ARCHIVE_ROOT;
if (!archiveRoot || !isAbsolute(archiveRoot)) throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const { renderTemplateSample } = await import(pathToFileURL(join(archiveRoot, 'apps/panel-backend/src/modules/subscription-templates/templates.dryrun.js')).href);
const dir = new URL('./testdata/', import.meta.url);
mkdirSync(dir, {recursive:true});
for (const [kind,text] of Object.entries(DEFAULT_TEMPLATE_BODIES)) {
  const type = kind as keyof typeof DEFAULT_TEMPLATE_BODIES;
  writeFileSync(new URL(type+'.sample',dir),renderTemplateSample(type,text));
}
