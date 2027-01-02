// Launch from the checkout containing the built panel. Output from either
// control pipe is never displayed. Only allowlisted diagnostics are printed.
'use strict'
const { spawn } = require('node:child_process')
const { createInterface } = require('node:readline')
const path = require('node:path')
const root = path.resolve(__dirname,'../..')
const windows = process.platform === 'win32'
if(process.argv.length !== 2 || !process.env.ICESLAB_JSQR_PATH) throw Error('expected ICESLAB_JSQR_PATH and no arguments')
const opts = {cwd: root, windowsHide: true, stdio:['pipe','pipe','pipe']}
const script = ['bash','scripts/ops/test-t20-card-pair.sh','--pipe']
const pg = windows ? spawn('wsl.exe',['-d','Ubuntu','--',...script],opts) : spawn(script[0],script.slice(1),opts)
const browser = spawn(process.execPath,['scripts/ops/test-t20-subscription-card.cjs','--pipe'],opts)
const results = []
let failed = false
for(const child of [pg,browser]) {
  child.stdin.on('error',e=>{ if(e.code !== 'EPIPE') failed = true })
  child.on('error',()=>{ failed = true; child.stdout.destroy(); child.stdin.destroy() })
  createInterface({input:child.stderr}).on('line',line=>{
    if (/^T20 PASS width=(1440|390) stale=blocked protocol=blocked closed=discarded downloads=1 offline=1 jsQR=exact external=0$/.test(line) ||
        /^--- PASS: TestTemplatePreviewIsIsolated \([0-9.]+s\)$/.test(line)) {
      results.push(line)
      console.log(line)
    } else if (/^T20 failed during [A-Za-z ]+$/.test(line) || /^ +template_isolation_test\.go:\d+: [a-zA-Z0-9 =_-]+$/.test(line)) {
      console.error(line)
    }
  })
}
pg.stdout.pipe(browser.stdin)
browser.stdout.pipe(pg.stdin)
const wait=child=>new Promise(resolve=>child.on('close',resolve))
Promise.all([wait(pg),wait(browser)]).then(([server,ui])=>{
  if(failed || server!==0 || ui!==0 || results.length!==3 ||
      ![1440,390].every(width=>results.some(s=>s.startsWith('T20 PASS width='+width+' '))) ||
      !results.some(s=>s.startsWith('--- PASS: '))) {
    console.error('T20 paired rehearsal failed', {server,ui})
    process.exitCode=1
  } else console.log('T20 paired rehearsal PASS')
})
