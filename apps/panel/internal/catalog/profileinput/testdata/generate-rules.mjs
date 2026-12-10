import fs from 'node:fs';import {resolve} from 'node:path';import {pathToFileURL} from 'node:url';const {PROTOCOL_CONFIG_SCHEMAS:defs}=await import(pathToFileURL(resolve('src/modules/inbounds/inbounds.schemas.ts')).href);
const q=JSON.stringify;
function emit(x,path){
 if(path==='xray.flow')return 'withDefault(nullableFlow(), "xtls-rprx-vision")';
 if(path==='xray.network')return 'withDefault(networkRule(), "raw")';
 const d=x._zod.def;let r;
 switch(d.type){
 case 'pipe':return emit(d.in,path);
 case 'object':return 'fields('+Object.entries(d.shape).map(([k,s])=>'field{'+q(k)+','+emit(s,path+'.'+k)+'}').join(',')+')';
 case 'string':r='text()';break;
 case 'number':r='numeric()';break;case 'boolean':return 'boolean()';
 case 'array':r='array('+emit(d.element,path+'[]')+')';break;
 case 'enum':return 'enum('+Object.values(d.entries).map(s=>q(s)).join(',')+')';
 case 'literal':return 'literal('+q(d.values[0])+')';
 case 'union':return 'either('+d.options.map(s=>emit(s,path)).join(',')+')';
 case 'optional':return 'optional('+emit(d.innerType,path)+')';case 'nullable':return 'nullable('+emit(d.innerType,path)+')';
 case 'default':return 'withDefault('+emit(d.innerType,path)+','+(Array.isArray(d.defaultValue)?'[]any{}':q(d.defaultValue))+')';
 default:throw Error(path+':'+d.type);
 }
 const checks=[]; for(const c of d.checks??[]){const t=c._zod.def;switch(t.check){
 case 'min_length':case 'max_length':case 'greater_than':case 'less_than':checks.push('limit('+q(t.check)+','+(t.minimum??t.maximum??t.value)+','+(t.inclusive??true)+')');break;
 case 'number_format':if(t.format!=='safeint')throw Error(t.format);checks.push('integer()');break;
 case 'string_format':checks.push('format('+q(t.format)+','+q(t.pattern?.source??'')+','+q(t.error?.({})??'')+')');break;
 default:throw Error(path+':'+t.check)}}
 if(checks.some(c=>c.startsWith('format("url",')))r='urlText()';return checks.length?'checked('+r+','+checks.join(',')+')':r
}
let s='// Code generated from PROTOCOL_CONFIG_SCHEMAS. DO NOT EDIT.\npackage profileinput\nfunc configRule(protocol string) rule {switch protocol {\n';for(const [p,d] of Object.entries(defs))s+='case '+q(p)+':return '+emit(d,p)+'\n';s+='};return nil}\n';fs.writeFileSync('../panel/internal/catalog/profileinput/config_gen.go',s)

