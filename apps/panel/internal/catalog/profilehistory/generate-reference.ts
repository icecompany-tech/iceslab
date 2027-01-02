// Run only after loading testdata/fixture.sql into the isolated fixture database.
import {writeFileSync} from 'node:fs';
import {isAbsolute,join} from 'node:path';
import {pathToFileURL} from 'node:url';

async function main(){
 const archiveRoot=process.env.ICESLAB_ARCHIVE_ROOT;
 if(!archiveRoot||!isAbsolute(archiveRoot))throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
 const legacy=(path:string)=>pathToFileURL(join(archiveRoot,path)).href;
 const {listProfileRevisions,diffProfileRevision}=await import(legacy('apps/panel-backend/src/modules/profiles/profiles.revisions.js'));
 const {prisma}=await import(legacy('apps/panel-backend/src/prisma.js'));
 const url=new URL(process.env.DATABASE_URL!);
 if(url.hostname!=='127.0.0.1'||url.pathname!=='/profilehistory_test')throw new Error('isolated fixture database required');
 const [legacy,edited,other]=[1,2,3].map(i=>'ca145111-0000-4000-8000-00000000000'+i) as [string,string,string];
 const rows = [
  await listProfileRevisions(legacy),await listProfileRevisions(legacy,1),await diffProfileRevision(legacy,1),
  await listProfileRevisions(edited),await listProfileRevisions(edited,3),await diffProfileRevision(edited,1),await diffProfileRevision(edited,32),
  await listProfileRevisions(other)
 ];
 writeFileSync(new URL('./testdata/fastify.json',import.meta.url),JSON.stringify(rows,null,2)+'\n');
}
main().finally(()=>prisma.$disconnect()).catch(()=>{console.error('profile history reference failed');process.exitCode=1});

