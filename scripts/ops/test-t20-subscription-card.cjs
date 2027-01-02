// Local Chromium only. In --pipe mode stdin and stdout belong exclusively to
// the disposable TestTemplatePreviewIsIsolated fixture. Never log its data.
'use strict'
const fs = require('node:fs')
const path = require('node:path')
const crypto = require('node:crypto')
const readline = require('node:readline')
const { chromium } = require(path.resolve('apps/panel-web/node_modules/playwright'))
const root = path.resolve('apps/panel-web/dist')
const origin = 'http://127.0.0.1:4178'
const paired = process.argv[2] === '--pipe'
const sha = (data) => crypto.createHash('sha256').update(data).digest('hex')
function check(ok, reason) { if (!ok) throw Error(reason) }
const decoder = process.env.ICESLAB_JSQR_PATH
check(decoder && path.isAbsolute(decoder) && fs.lstatSync(decoder).isFile() &&
  sha(fs.readFileSync(decoder)) === 'bc40c8a15196236b2314db0856f72ca0b49980cd5413b8c852a7349f5fee0859', 'jsQR pin')
const decode = require(decoder)
let stage = 'setup'
let lines
async function readFixture(command) {
  if (!paired) return ['11111111-1111-4111-8111-111111111111', 'product-access-a', 'fixture_123456789', 'https://s2-edge.example.test:8443', '/sub', 'xray']
  process.stdout.write(command + '\n')
  const row = await lines.next()
  check(!row.done && row.value.length < 512, 'missing data')
  const values = JSON.parse(row.value)
  check(Array.isArray(values) && values.length === 6 && /^[a-f0-9-]{36}$/.test(values[0]) &&
    values[1] === 'product-access-a' && /^[A-Za-z0-9_-]{43}$/.test(values[2]) &&
    values[3] === 'https://s2-edge.example.test:8443' && values[4] === '/sub' && values[5] === 'xray', 'fixture mismatch')
  return values
}

async function verify(browser, initial, width) {
  const [id, username, subscriptionToken, publicUrl, subscriptionPathPrefix, selectedProtocol] = initial
  const page = await browser.newPage({ locale: 'ru-RU', viewport: { width, height: 900 }, serviceWorkers: 'block' })
  page.setDefaultTimeout(6000)
  const squad = '00000000-0000-0000-0000-000000000001'
  const user = {id,username,subscriptionToken,shortId:'paccess-a',status:'active',expireAt:null,
    trafficLimitBytes:null,trafficUsedBytes:0,lifetimeTrafficBytes:0,trafficLimitStrategy:'month',lastTrafficResetAt:null,
    lastOnlineAt:null,firstConnectedAt:null,lastConnectedNodeId:null,lastConnectedNodeName:null,
    subRevokedAt:null,hwidDeviceLimit:null,description:null,tag:null,telegramId:null,email:null,
    groupIds:[squad],createdAt:'2026-12-01T10:00:00Z'}
  const profile = '/api/users/'+id
  const fake = {
 "/api/dashboard/overview":{users:{total:0,byStatus:{},onlineNow:0,onlineToday:0},traffic:{todayBytes:0,yesterdayBytes:0,last7dBytes:0,prev7dBytes:0,last30dBytes:0,prev30dBytes:0,calendarMonthBytes:0,currentYearBytes:0,last24hHourly:[]},system:{onlineNodeCount:0,totalNodeCount:0},inventory:{profileCount:0,squadCount:0,hostCount:0},host:null,nodes:[]},
 "/api/auth/me":{id:'1',username:'admin',role:'admin'},
 "/api/settings/public":{brandName:'Iceslab'},
 "/api/system/version":{current:'0.4.0+dev',latest:null,updateAvailable:false,releaseUrl:null,stars:null,checkedAt:null},
 "/api/queues":{queues:[]},
    "/api/queues/notifications/jobs":{queue:{name:"notifications",paused:false,failed:0,waiting:0,active:0,delayed:0,completed:0,completed24h:0},rows:[],pageSize:50},

    '/api/users':{users:[user], total:1},
    '/api/squads':{squads:[{id:squad,name:'All',description:null,hostIds:[],profileIds:[],memberCount:1,hwidDeviceLimit:null}]},
    '/api/nodes':{nodes:[],total:0}, '/api/users/tags':{tags:[]},
    '/api/auth/status':{panel:{publicUrl,subscriptionPathPrefix}},
    [profile]:user,
    [profile+'/endpoints']:{endpoints:[443,444].map(port=>({protocol:selectedProtocol,label:'xray',nodeId:'n1',host:'edge.example.test',port,uri:'vless://fixture'}))},
    [profile+'/delivery']:{}, [profile+'/hwid-devices']:{devices:[]},
  }
  let failed=false, downloads=0, reads=0, endpointReads=0, addressReads=0, pending
  page.on('pageerror',()=>{failed=true})
  page.on('download',()=>{downloads++})
  await page.route('**/*',async route=>{
    const request=route.request(), u=new URL(request.url())
    if(u.origin!==origin || request.method()!=='GET') {failed=true;return route.abort()}
    if(u.pathname.startsWith('/api/')) {
      if(!Object.hasOwn(fake,u.pathname)) {failed=true;return route.fulfill({status:404,json:{}})}
      if(u.pathname==='/api/auth/status') addressReads++
      if(u.pathname===profile+'/endpoints') {
        endpointReads++
        if(endpointReads===3) return route.fulfill({json:{endpoints:[]}})
      }
      if(u.pathname===profile) {
        reads++
        if(reads===1) return route.fulfill({json:{...user,subRevokedAt:'2027-01-01T00:00:00Z'}})
        if(reads===2) return route.fulfill({json:user})
        if(reads===3) return new Promise(resolve=>{pending=()=>resolve(route.fulfill({json:user}))})
        const current=await readFixture('read '+width)
        check(JSON.stringify(current)===JSON.stringify(initial),'owner changed')
      }
      return route.fulfill({json:fake[u.pathname]})
    }
    const file=path.resolve(root,u.pathname==='/users'?'index.html':u.pathname.slice(1))
    if(!file.startsWith(root+path.sep)||!fs.existsSync(file)||!fs.statSync(file).isFile())return route.fulfill({status:404})
    return route.fulfill({path:file})
  })
  stage='open users'
  await page.goto(origin+'/users')
  await page.getByText(username,{exact:true}).first().click()
  const dialog=page.getByRole('dialog')
  const protocol=dialog.getByRole('combobox',{name:'Что отдаёт ссылка'})
  await protocol.selectOption('xray')
  const button=name=>dialog.getByRole('button',{name,exact:true})
  const open=async()=>{
    await button('Подготовить карточку перехода').click()
    const save=button('Проверить и скачать')
    check(await save.isDisabled(),'date is required')
    await dialog.getByLabel('Дата отключения прежнего адреса').fill('2027-01-15')
    await save.click()
  }
  stage='refuse stale link'
  await open()
  await dialog.getByText(/Не удалось подтвердить адрес/).waitFor()
  check(downloads===0 && reads===1,'stale export')
  stage='refuse missing protocol'
  await button('Скрыть карточку перехода').click()
  await open()
  await dialog.getByText(/Не удалось подтвердить адрес/).waitFor()
  check(downloads===0 && reads===2 && endpointReads===3,'missing protocol export')
  stage='discard delayed answer'
  const waiting=page.waitForRequest(r=>new URL(r.url()).pathname===profile)
  await button('Проверить и скачать').click()
  await waiting
  await button('Скрыть карточку перехода').click()
  const received=page.waitForResponse(r=>new URL(r.url()).pathname===profile)
  pending()
  await received
  stage='download'
  const event=page.waitForEvent('download')
  await open()
  const download=await event
  check(download.suggestedFilename()==='subscription.html','unsafe filename')
  const chunks=[]
  for await (const chunk of await download.createReadStream()) chunks.push(chunk)
  const html=Buffer.concat(chunks).toString('utf8')
  await download.delete()
  check(!failed && downloads===1 && reads===4 && endpointReads===5 && addressReads===5,'unexpected browser activity')
  check(!html.includes(username) && !html.includes(id),'user metadata')
  check(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'operator geometry')
  await page.close()
  stage='read offline card'
  const card=await browser.newPage({viewport:{width,height:900},serviceWorkers:'block'})
  await card.route('**/*',r=>{failed=true;return r.abort()})
  await card.context().setOffline(true)
  await card.setContent(html)
  check(await card.getByRole('listitem').count()===3 && await card.getByText('2027-01-15').count()===1,'instructions')
  const text=await card.locator('code').innerText()
  check(text===publicUrl+subscriptionPathPrefix+'/'+subscriptionToken+'?protocols=xray','wrong destination')
  check(await card.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),'card geometry')
  stage='independent QR decode'
  const png=await card.getByRole('img',{name:'QR-код подписки'}).screenshot()
  const [w,h,rgba]=await card.evaluate(async bytes=>{
    const image=await createImageBitmap(new Blob([Uint8Array.from(bytes)],{type:'image/png'}))
    const canvas=document.createElement('canvas')
    canvas.width=image.width
    canvas.height=image.height
    const ctx=canvas.getContext('2d')
    ctx.drawImage(image,0,0)
    return [image.width,image.height,Array.from(ctx.getImageData(0,0,image.width,image.height).data)]
  },Array.from(png))
  const result=decode(Uint8ClampedArray.from(rgba),w,h)
  check(!failed && result?.data===text,'QR mismatch')
  await card.close()
  if(paired) process.stdout.write('qr '+width+' '+sha(result.data)+'\n')
  console.error('T20 PASS width='+width+' stale=blocked protocol=blocked closed=discarded downloads=1 offline=1 jsQR=exact external=0')
}

async function run() {
  check(process.argv.length===(paired?3:2),'unexpected arguments')
  if(paired) lines=readline.createInterface({input:process.stdin})[Symbol.asyncIterator]()
  const browser=await chromium.launch({headless:true})
  try {
    const initial=await readFixture('T20/1')
    for(const width of [1440,390]) await verify(browser,initial,width)
  } finally {
    await browser.close()
    if(paired) process.stdin.destroy()
  }
}
run().catch(()=>{ console.error('T20 failed during '+stage);process.exitCode=1 })
