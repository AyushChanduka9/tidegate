// Films the running system for docs/demo.mp4. Everything on screen is the real
// dashboard; captions, the pointer and the end card are drawn over it. Slow
// stretches are sped up and say so. Needs `make dev`; run it with `make video`.
import { chromium } from 'playwright'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { writeFile } from 'node:fs/promises'

const app = process.env.TIDEGATE_URL ?? 'http://localhost:8080'
const [video, poster] = process.argv.slice(2)
const fps = 30
// The browser's own scale gives real 1920x1080 pictures. An emulated one would
// film 1280x720.
const browser = await chromium.launch({ args: ['--force-device-scale-factor=1.5', '--window-size=1280,720', '--hide-scrollbars'] })
const context = await browser.newContext({ viewport: null, bypassCSP: true, colorScheme: 'light' })
const page = await context.newPage()
await page.goto(app)
await page.waitForSelector('.hero')

await page.addStyleTag({
  content: `
  #film { position: fixed; inset: 0; z-index: 999; pointer-events: none; font-family: 'Schibsted Grotesk Variable', sans-serif; }
  #film .say { position: absolute; left: 50%; bottom: 28px; transform: translateX(-50%); width: max-content; max-width: 1000px; padding: 14px 26px; border-radius: 10px; background: #06262df2; color: #fff; font-size: 27px; line-height: 1.3; font-weight: 600; text-align: center; text-wrap: balance; transition: opacity .25s; }
  #film .fast { position: absolute; top: 72px; right: 24px; padding: 6px 14px; border-radius: 8px; background: #ff7a59; color: #2a0d05; font-size: 20px; font-weight: 700; }
  #film .pointer { position: absolute; left: 0; top: 0; width: 26px; }
  #film .end { position: absolute; inset: 0; display: grid; place-content: center; gap: 18px; background: #0a363f; color: #fff; text-align: center; opacity: 0; transition: opacity .5s; }
  #film .end b { font-size: 76px; letter-spacing: -.02em } #film .end p { margin: 0; font-size: 28px; color: #cfe6e1 } #film .end p.link { color: #ffb49f; font-weight: 600 }
  #film [hidden] { display: none }`,
})
await page.evaluate(() => {
  const el = document.createElement('div')
  el.id = 'film'
  el.innerHTML = `<div class="say" style="opacity:0"></div><div class="fast" hidden></div>
    <svg class="pointer" viewBox="0 0 24 24"><path d="M4 2v17l4.6-4.2 3 6.6 3-1.4-3-6.4H18z" fill="#111" stroke="#fff" stroke-width="1.5"/></svg>
    <div class="end"><b>Tidegate</b><p>Safe, gradual config rollout that undoes itself</p><p>Go, Postgres, Prometheus, React</p><p class="link">ayushchanduka9.github.io/tidegate</p><p class="link">github.com/AyushChanduka9/tidegate</p></div>`
  document.body.append(el)
  addEventListener('mousemove', (e) => (el.querySelector('.pointer').style.transform = `translate(${e.clientX - 4}px,${e.clientY - 2}px)`), true)
})

const cdp = await context.newCDPSession(page)
const shots = [] // {at, data}
cdp.on('Page.screencastFrame', ({ data, metadata, sessionId }) => {
  shots.push({ at: metadata.timestamp, data: Buffer.from(data, 'base64') })
  void cdp.send('Page.screencastFrameAck', { sessionId })
})
const speeds = [] // {at, by}
const wait = (ms) => page.waitForTimeout(ms)
const say = (text) => page.evaluate((t) => { const s = document.querySelector('#film .say'); if (t) s.textContent = t; s.style.opacity = t ? 1 : 0 }, text)
async function speed(by) {
  await page.evaluate((n) => { const f = document.querySelector('#film .fast'); f.hidden = n === 1; f.textContent = `${n}x speed` }, by)
  speeds.push({ at: Date.now() / 1000, by })
}
const moving = [] // [from, to], to report how smooth the motion came out
let mouse = [900, 420]
async function moveTo(x, y) {
  const [x0, y0] = mouse
  const began = Date.now() / 1000
  for (let i = 1; i <= 28; i++) {
    const t = i / 28
    const e = t * t * (3 - 2 * t)
    await page.mouse.move(x0 + (x - x0) * e, y0 + (y - y0) * e)
    await wait(16)
  }
  mouse = [x, y]
  moving.push([began, Date.now() / 1000])
}
async function click(locator) {
  const b = await locator.boundingBox()
  await moveTo(b.x + b.width / 2, b.y + b.height / 2)
  await wait(250)
  await page.mouse.down()
  await page.mouse.up()
}
async function scrollTo(selector, gap) {
  const began = Date.now() / 1000
  await page.evaluate(([s, g]) => scrollTo({ top: document.querySelector(s).getBoundingClientRect().top + scrollY - g, behavior: 'smooth' }), [selector, gap])
  await wait(500)
  moving.push([began, Date.now() / 1000])
  await wait(400)
}
const until = (text, timeout = 60_000) => page.waitForFunction((t) => document.querySelector('.head')?.innerText.includes(t), text, { timeout })

await page.mouse.move(...mouse)
await cdp.send('Page.startScreencast', { format: 'jpeg', quality: 90, maxWidth: 1920, maxHeight: 1080 })
await wait(700)
await say('One bad config file can take down every server at once.')
await wait(4200)
await say('Tidegate lets a change through to a few servers, and takes it back when it breaks.')
await wait(4800)

await say('')
await scrollTo('.compare .pick', 16)
await say('A mistake like the one behind Cloudflare’s outage of 5 December 2025, rebuilt in small.')
await wait(4300)
await click(page.getByRole('button', { name: 'Play again' }))
const hit = await page.locator('.fleets .big').allInnerTexts()
await wait(900)
await say(`Pushed everywhere, it hits ${hit[0]} servers. With Tidegate, ${hit[2]}.`)
await wait(5500)

await say('')
await page.evaluate(() => scrollTo({ top: 0, behavior: 'smooth' }))
await wait(900)
await click(page.locator('.hero .button'))
await page.waitForSelector('.accounts')
await say('Now the whole system: 164 simulated servers in six services.')
await wait(1500)
await click(page.locator('.accounts button').first())
await page.waitForSelector('.scenarios')
await wait(3300)

await scrollTo('.scenarios', 70)
await say('Break it on purpose: send one region’s payments to a provider that is switched off.')
await wait(3500)
await click(page.getByLabel('Launch: One region loses payments'))
await page.waitForSelector('.grid')
await say('The first wave is three servers, one in each region.')
await scrollTo('.head', 70)
await wait(1500)
await scrollTo('.waves', 70)
await wait(2500)
const posterAt = Date.now() / 1000
await speed(2)
await say('Each is compared with unchanged servers in its own region.')
await until('rolled back')
await speed(1)
await say('Payments in ap fail. The other two regions are fine.')
await wait(3800)
await scrollTo('.head', 70)
await say('All 24 servers are back on the old version. Nobody pressed a button.')
await wait(4800)

await say('')
await click(page.locator('.head a'))
await page.waitForSelector('.chart, svg')
await wait(1200)
await say('Every decision is on record, with the numbers behind it.')
await wait(3300)
await page.evaluate(() => scrollBy({ top: 420, behavior: 'smooth' }))
await wait(4000)
await say('')
await page.evaluate(() => (document.querySelector('#film .end').style.opacity = 1))
await wait(5000)
const end = Date.now() / 1000
await cdp.send('Page.stopScreencast')
await browser.close()

// The browser sends a picture when something changes. Lay them out at a steady
// rate, and step faster through the stretches marked as sped up.
const ffmpeg = spawn('ffmpeg', ['-loglevel', 'error', '-y', '-f', 'mjpeg', '-framerate', `${fps}`, '-i', '-', '-vf', 'format=yuv420p', '-c:v', 'libx264', '-crf', '21', '-movflags', '+faststart', video], { stdio: ['pipe', 'inherit', 'inherit'] })
let n = 0
let frames = 0
for (let t = shots[0].at; t < end; frames++) {
  while (n + 1 < shots.length && shots[n + 1].at <= t) n++
  if (!ffmpeg.stdin.write(shots[n].data)) await once(ffmpeg.stdin, 'drain')
  t += (speeds.findLast((s) => s.at <= t)?.by ?? 1) / fps
}
ffmpeg.stdin.end()
const [code] = await once(ffmpeg, 'close')
if (code) throw new Error(`ffmpeg ended with ${code}`)
await writeFile(poster, shots.findLast((s) => s.at <= posterAt).data)
const seconds = moving.reduce((sum, [from, to]) => sum + to - from, 0)
const drawn = shots.filter((s) => moving.some(([from, to]) => s.at >= from && s.at <= to)).length
console.log(`${(frames / fps).toFixed(1)} seconds of video, ${Math.round(drawn / seconds)} pictures a second while something moves`)
