// Run only after loading testdata/fixture.sql into the isolated fixture database.
import {writeFileSync} from 'node:fs';
import {listProfileRevisions,diffProfileRevision} from '../../../../panel-backend/src/modules/profiles/profiles.revisions.js';
import {prisma} from '../../../../panel-backend/src/prisma.js';

async function main(){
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

