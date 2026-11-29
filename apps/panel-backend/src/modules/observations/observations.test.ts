import { randomUUID, createHash } from 'node:crypto';
import { afterAll, beforeAll, expect, it, vi } from 'vitest';
import { buildApp } from '../../app.js';
import { prisma } from '../../prisma.js';
import { cleanDatabase } from '../../../tests/helpers/db.js';
import { registerAndLogin } from '../../../tests/helpers/auth.js';
import { getPolicy, saveObservations, settingsKey } from './torrents.service.js';
import { NodeTransport } from '../nodes/nodes.transport.js';
import { nodeUsersQueue } from '../users/users.queue.js';
import { registerUserEventHandlers } from '../users/users.events.js';
import { eventBus } from '../../lib/infra/event-bus.js';
import { config } from '../../config.js';
import { closeRedis } from '../../lib/infra/redis.js';

let app:Awaited<ReturnType<typeof buildApp>>;
let headers:{authorization:string};
beforeAll(async()=>{app=await buildApp();await cleanDatabase();headers={authorization:'Bearer '+await registerAndLogin(app)};});
afterAll(async()=>{vi.restoreAllMocks();await app.close();await prisma.$disconnect();await closeRedis();});
const settings='/api/torrents/settings';

it('keeps live observations and restart behind the operator session, and reports stale confirmations',async()=>{
  expect((await app.inject({url:'/api/sessions'})).statusCode).toBe(401);
  const token='icp_'+randomUUID();
  await prisma.apiToken.create({data:{name:'fixture',tokenHash:createHash('sha256').update(token).digest('hex'),scopes:['*']}});
  expect((await app.inject({url:'/api/sessions',headers:{authorization:'Bearer '+token}})).statusCode).toBe(403);
  const node=await prisma.node.create({data:{name:'observed',address:'127.0.0.1:1',status:'online',heartbeatSecret:Buffer.alloc(32)}});
  const ticket='aa'.repeat(24);
  vi.spyOn(NodeTransport.prototype,'getLiveSessions').mockResolvedValue({rows:[{email:'fixture',address:'192.0.2.7',lastSeen:1700000000,removed:true}],complete:true,ticket});
  const res=await app.inject({url:'/api/sessions',headers});
  expect(res.statusCode).toBe(200);
  expect(res.headers['cache-control']).toBe('no-store');
  expect(res.json().rows[0]).toMatchObject({nodeId:node.id,ticket,address:'192.0.2.7',removed:true});
  const restart=vi.spyOn(NodeTransport.prototype,'restartSessionCore').mockResolvedValue({restarted:true});
  const payload={ticket,engine:'xray',scope:'all-xray-connections',email:'fixture',address:'192.0.2.7'};
  const path='/api/nodes/'+node.id+'/sessions/restart';
  expect((await app.inject({method:'POST',url:path,headers,payload:{...payload,scope:'one'}})).statusCode).toBe(400);
  expect(restart).not.toHaveBeenCalled();
  expect((await app.inject({method:'POST',url:path,headers,payload})).json()).toEqual({restarted:true});
  const {NodeRequestError}=await import('../nodes/nodes.transport.js');
  restart.mockRejectedValue(new NodeRequestError('stale',409,null));
  expect((await app.inject({method:'POST',url:path,headers,payload})).statusCode).toBe(409);
  expect(await prisma.adminAuditEvent.count({where:{action:'node.sessions.restart'}})).toBe(2);
});

it('returns native Hysteria TCP stream bytes without the requested destination or an Xray restart ticket',async()=>{
  await prisma.node.create({data:{name:'hy-observed',address:'127.0.0.1:3',status:'online',heartbeatSecret:Buffer.alloc(32)}});
  const source=vi.spyOn(NodeTransport.prototype,'getLiveSessions');
  const userId=randomUUID();
  source.mockResolvedValue({complete:true,sources:['hysteria'],rows:[],streams:[{
    userId,startedAt:'2026-11-29T00:00:00Z',lastActiveAt:'2026-11-29T00:00:02Z',bytes:'123456',removed:true,
    req_addr:'fixture-private-target.invalid',
  }]});
  const res=await app.inject({url:'/api/sessions',headers});
  expect(res.statusCode).toBe(200);
  expect(res.json().rows[0]).toMatchObject({engine:'hysteria',bytes:'123456',ticket:null,address:null,removed:true});
  expect(res.body).not.toContain('fixture-private-target');
});

it('records new observations once, gates threshold changes and closes subscription access only on fresh confirmed policy evidence',async()=>{
  const node=await prisma.node.create({data:{name:'local-observation',address:'127.0.0.1:2',status:'online',heartbeatSecret:Buffer.alloc(32)}});
  const group=await prisma.group.create({data:{name:'observe-fixture'}});
  const profile=await prisma.profile.create({data:{name:'observation-profile',protocol:'xray',config:{subprotocol:'vless',security:'none',network:'ws',path:'/local',flow:''}}});
  await prisma.groupProfile.create({data:{groupId:group.id,profileId:profile.id}});
  await prisma.profileNodeBinding.create({data:{nodeId:node.id,profileId:profile.id,port:30443,transport:'tcp',hosts:{create:{remark:'local',addressOverride:'test.invalid'}}}});
  const user=await prisma.user.create({data:{username:'local-fixture',shortId:'local-observe',subscriptionToken:randomUUID().replaceAll('-',''),
    hysteriaPassword:'synthetic',amneziawgPrivateKey:'synthetic',amneziawgPublicKey:'synthetic',xrayUuid:randomUUID(),naivePassword:'synthetic',
    enabledProtocols:['xray'],groupMembers:{create:{groupId:group.id}}}});
  const sub=()=>app.inject({url:config.SUBSCRIPTION_PATH_PREFIX+'/'+user.subscriptionToken+'?format=raw'});
  expect((await sub()).body).toContain('vless://');
  const base={recording:true,retentionDays:30,threshold:2,windowHours:1,action:'notify'};
  const put=(payload:object)=>app.inject({method:'PUT',url:settings,headers,payload});
  expect((await put(base)).statusCode).toBe(200);
  async function since(seconds:number){
    await prisma.appSetting.update({where:{key:settingsKey},data:{updatedAt:new Date(Date.now()-seconds*1000)}});
    return getPolicy();
  }
  const first=await since(10);
  const sample=(id:string,age:number,count:number)=>({id:id.repeat(32),userId:user.id,at:Math.floor(Date.now()/1000)-age,count});
  const report=async(s:ReturnType<typeof sample>,p=first)=>saveObservations(node.id,{reporting:true,samples:[s]},p);
  const note=sample('a',6,3);
  await report(note);
  await report(note);
  const rows=async(q='')=>(await app.inject({url:'/api/torrents/attempts?period=24h'+q,headers})).json();
  expect((await rows()).rows[0]).toMatchObject({count:3,action:'notify',disabled:false,thresholdReached:true});
  const aggressive={...base,action:'disable'};
  expect((await put(aggressive)).statusCode).toBe(409);
  expect((await put({...aggressive,confirmAutoDisable:true})).statusCode).toBe(200);
  const second=await since(3);
  await report(note,second);
  expect((await rows()).rows[0]).toMatchObject({action:'notify',thresholdReached:false});
  expect((await sub()).statusCode).toBe(200);
  const queued=vi.spyOn(nodeUsersQueue,'add').mockResolvedValue({} as never);
  registerUserEventHandlers();
  const emitted=vi.spyOn(eventBus,'emit');
  try{
    const fresh=sample('b',1,2);
    await Promise.all([report(fresh,second),report(fresh,second)]);
    expect(emitted.mock.calls.filter(([event])=>event==='user.status-changed')).toHaveLength(1);
    expect(queued).toHaveBeenCalledWith('removeUser',{userId:user.id});
    expect((await sub()).statusCode).toBe(403);
    expect((await rows('&disabled=true&search=fixture')).rows[0]).toMatchObject({count:5,action:'disable',disabled:true,actionDetails:{threshold:2,windowHours:1,attempts:2}});
    expect((await rows('&offset=9')).rows).toEqual([]);
    expect((await rows('&search=absent')).total).toBe(0);
    expect((await put({...aggressive,threshold:1})).statusCode).toBe(409);
  }finally{emitted.mockRestore();queued.mockRestore();}
});
