import {writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';
async function main(){
 const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
 if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
 const legacy=(path:string)=>pathToFileURL(join(archiveRoot,path)).href;
 const {prisma}=await import(legacy('apps/panel-backend/src/prisma.js'));
 const {catalogInventory}=await import(legacy('apps/panel-backend/src/modules/core-releases/entries.js'));
 const {managedCatalog,managedChoices,wizardChoices}=await import(legacy('apps/panel-backend/src/modules/core-releases/xray-catalog.js'));
 const {catalog,hysteriaReleaseReady,allowed,native}=await import(legacy('apps/panel-backend/src/modules/core-releases/catalog.js'));
 const {recipeDetail}=await import(legacy('apps/panel-backend/src/modules/core-releases/install-recipes.js'));
 const u=new URL(process.env.DATABASE_URL!); if(u.hostname!=='127.0.0.1'||u.pathname!=='/corerelease_test')throw new Error('local corerelease_test required');
 const custom='ca145111-0000-4000-8000-000000000007';
 const rows:Record<string,unknown>={};
 for(const lang of ['ru','en'] as const)rows['?lang='+lang]=await catalogInventory(lang);
 for(const engine of ['amneziawg','naive','tproxy-server'] as const)rows['/'+engine+'/recipe']=recipeDetail(engine);
 rows['/hysteria']=await catalog();
 const [src,rs]=await Promise.all([prisma.coreReleaseSource.findUniqueOrThrow({where:{engine:'hysteria'}}),prisma.catalogRelease.findMany({where:{engine:'hysteria',published:true},orderBy:{createdAt:'desc'}})]);
 const releases=rs.filter(r=>allowed(r.version)&&hysteriaReleaseReady(r)).map(({label,version})=>({label,version}));
 const label=src.recommended??native.pinned;
 rows['/hysteria/choices']={recommended:native.releases.some(r=>r.version===label)||releases.some(r=>r.label===label)?label:null,releases};
 for(const id of ['xray','singbox','mtproto','mieru',custom]){rows['/'+id]=await managedCatalog(id);rows['/'+id+'/choices']=await managedChoices(id)}
 rows['/xray/choices?includeSources=true&arch=amd64']=await wizardChoices('xray','amd64');
 rows['/xray/choices?includeSources=true&arch=armv7']=await wizardChoices('xray','armv7');
 writeFileSync(new URL('./testdata/fastify.json',import.meta.url),JSON.stringify(rows,null,2)+'\n');
}
main().finally(()=>prisma.$disconnect()).catch(e=>{console.error('fixture generation failed',e?.name,e?.code);process.exitCode=1})
