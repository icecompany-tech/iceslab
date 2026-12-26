import {writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';

const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const {checkTemplateBody,TemplateInvalidError}=await import(pathToFileURL(join(archiveRoot,'apps/panel-backend/src/modules/subscription-templates/templates.parse.js')).href);
const cases=['1: a\n01: b','010: a\n10: b','0o10: a\n8: b','0xff: a\n255: b','1.0: a\n1e0: b','0: a\n-0: b','9007199254740992: a\n9007199254740993: b','1: a\n"1": b','true: a\nTrue: b','~: a\nNULL: b','.NaN: a\n.nan: b','0b10: a\n2: b',
'value: *missing','--- {value: *missing}', 'value: *forward\nlater: &forward hello','proxies: [*unknown]\niceslab:\n  routing: wrong','iceslab: *missing','value: *missing\n1: a\n01: b','# header\n---\nvalue: *missing\n1: a\n01: b','--- {value: *missing, 1: a, 01: b}', 'value: |\n  *missing\nalias: *unknown','v: *missing\niceslab: {includeHiddenHosts: true}','*missing','root: [*first, *second, *first]'];
const rows = cases.map(body=>{try{checkTemplateBody('mihomo',body);return {body,ok:true}}catch(e){if(e instanceof TemplateInvalidError)return {body,ok:false,message:e.message,line:e.line,column:e.column};throw e}});
writeFileSync(new URL('./testdata/yaml-parity.json',import.meta.url),JSON.stringify(rows,null,2)+'\n');
