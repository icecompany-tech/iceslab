// The canonical bodies remain in Fastify until the migration is complete.
// Generate Go string constants so their line endings are stable on Windows.
import { writeFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { TEMPLATE_TYPES } from '../../../../../packages/shared/src/transport-support.js';
import { DEFAULT_TEMPLATE_BODIES, DEFAULT_TEMPLATE_IDS, DEFAULT_TEMPLATES_REVISION, DEFAULT_TEMPLATE_NAME } from '../../../../panel-backend/src/modules/subscription-templates/templates.defaults.js';

const str = (value:string) => JSON.stringify(value);
const rows = TEMPLATE_TYPES.map(type=>'  { ID:'+str(DEFAULT_TEMPLATE_IDS[type])+', Type:'+str(type)+', Name:'+str(DEFAULT_TEMPLATE_NAME)+', Body:'+str(DEFAULT_TEMPLATE_BODIES[type])+', IsDefault:true, IsBuiltIn:true, UpdatedAt:'+str(DEFAULT_TEMPLATES_REVISION)+', CurrentRevision:1 },');
const file = fileURLToPath(new URL('./defaults.go',import.meta.url));
writeFileSync(file,'// Code generated from templates.defaults.ts; DO NOT EDIT.\npackage templates\n\nfunc defaults() []Template { return []Template{\n'+rows.join('\n')+'\n} }\n');
execFileSync('gofmt',['-w',file]);
