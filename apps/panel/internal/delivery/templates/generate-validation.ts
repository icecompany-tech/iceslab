// Record the exact validation response for parser cases in the Fastify editor.
import {writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';

const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const {checkTemplateBody,TemplateInvalidError}=await import(pathToFileURL(join(archiveRoot,'apps/panel-backend/src/modules/subscription-templates/templates.parse.js')).href);
const jsonCases=['{','[','{bad:1}','{"a":}','{} 1','{"ice":1,}','x','undefined','{"ok":\nfalse\n,"bad":}','!','\r\n{"🧊":2,}','{"iceslab":{"includeHiddenHosts":1}}'];
const yamlCases=['a: 1\na: 2\n','iceslab: nope','iceslab:\n  extra: true','proxy-groups:\n  - iceslab:\n      include-proxies: 2'];
const cases = [...jsonCases.map(body=>({type:'singbox' as const,body})),...yamlCases.map(body=>({type:'mihomo' as const,body}))];
const fixtures = cases.map(({type,body})=>{
  try { checkTemplateBody(type,body); }
  catch(e) { if (e instanceof TemplateInvalidError)return {type,body,message:e.message,line:e.line,column:e.column}; throw e; }
  throw new Error('unexpectedly valid test fixture');
});
writeFileSync(new URL('./testdata/validation.json',import.meta.url),JSON.stringify(fixtures,null,2)+'\n');
