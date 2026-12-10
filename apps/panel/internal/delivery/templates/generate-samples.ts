// Reference files for the operator dry run. The three peers are synthetic.
import { mkdirSync, writeFileSync } from 'node:fs';
import { DEFAULT_TEMPLATE_BODIES } from '../../../../panel-backend/src/modules/subscription-templates/templates.defaults.js';
import { renderTemplateSample } from '../../../../panel-backend/src/modules/subscription-templates/templates.dryrun.js';
const dir = new URL('./testdata/', import.meta.url);
mkdirSync(dir, {recursive:true});
for (const [kind,text] of Object.entries(DEFAULT_TEMPLATE_BODIES)) {
  const type = kind as keyof typeof DEFAULT_TEMPLATE_BODIES;
  writeFileSync(new URL(type+'.sample',dir),renderTemplateSample(type,text));
}
