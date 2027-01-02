// Only disposable synthetic rows in the dedicated fixture database.
import {readFileSync, writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';
async function main(){
 const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
 if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
 const legacy=(path:string)=>pathToFileURL(join(archiveRoot,path)).href;
 const {prisma}=await import(legacy('apps/panel-backend/src/prisma.js'));
 const {updateProfile,restoreProfileRevision}=await import(legacy('apps/panel-backend/src/modules/profiles/profiles.service.js'));
 const {splitProfileConfig}=await import(legacy('apps/panel-backend/src/modules/profiles/profiles.revisions.js'));
 const url=new URL(process.env.DATABASE_URL!);
 if(url.hostname!=='127.0.0.1'||url.pathname!=='/profilehistory_test')throw new Error('dedicated fixture required');
 const cases=JSON.parse(readFileSync(new URL('./testdata/edit-cases.json',import.meta.url),'utf8'));
 const rows=[];
 for(const [protocol,initial,updated] of cases){
 if(protocol==='amneziawg'){Object.assign(initial,{serverPrivateKey:'fixture-only',serverPublicKey:'fixture-public'});updated.serverPublicKey='fixture-public'}
 const name='oracle-edit-'+protocol;
 const {id}=await prisma.profile.create({data:{name,protocol,config:{}}});
 try{
 const capture=async()=>{const p=await prisma.profile.findUniqueOrThrow({where:{id}});return {protected:splitProfileConfig(p.protocol,p.config).protectedConfig,operator:splitProfileConfig(p.protocol,p.config).operator}};
 await updateProfile(id,{config:initial},{source:'form',keepSecrets:true});
 const a=await capture();
 await updateProfile(id,{config:updated},{source:'console',keepSecrets:true});
 const b=await capture();
 await updateProfile(id,{description:null},{});
 const res=await restoreProfileRevision(id,{revision:2,expectedCurrentRevision:3},{});
 const c=await capture();
 const history=await prisma.profileRevision.findMany({where:{profileId:id},orderBy:{revision:'asc'},select:{revision:true,kind:true,source:true,protectedVersion:true,restoredFrom:true,document:true}});
 rows.push({protocol,restored:res,protectedPreserved:JSON.stringify(a.protected)===JSON.stringify(b.protected)&&JSON.stringify(b.protected)===JSON.stringify(c.protected),history});
 }catch(e){console.error('fixture failed for',protocol,(e as any).issues?.map((x:any)=>[x.code,x.path]));throw e}finally{await prisma.profile.delete({where:{id}})}
 }
 writeFileSync(new URL('./testdata/edit-fastify.json',import.meta.url),JSON.stringify(rows,null,2)+'\n');
}
main().finally(()=>prisma.$disconnect()).catch((e)=>{console.error('synthetic edit reference failed:',e?.constructor?.name);process.exitCode=1});
