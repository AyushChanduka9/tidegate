// Films the running system for docs/demo.mp4. Everything on screen is the real
// dashboard in real time. Captions, the pointer and the end card are drawn over
// it. narration.m4a is an AI voice, Spero-1, reading the captions, and
// narration.json says where in it each line is. music.m4a was made for this
// film. Needs `make dev`; run it with `make video`.
import { chromium } from 'playwright'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { readFile, writeFile } from 'node:fs/promises'

const app = process.env.TIDEGATE_URL ?? 'http://localhost:8080'
const [video, poster] = process.argv.slice(2)
const lines = JSON.parse(await readFile('narration.json'))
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
  #film .pointer { position: absolute; left: 0; top: 0; width: 26px; }
  #film .end { position: absolute; inset: 0; display: grid; place-content: center; gap: 18px; background: #0a363f; color: #fff; text-align: center; opacity: 0; transition: opacity .5s; }
  #film .end b { font-size: 76px; letter-spacing: -.02em } #film .end p { margin: 0; font-size: 28px; color: #cfe6e1 } #film .end p.link { color: #ffb49f; font-weight: 600 }
`,
})
await page.evaluate(() => {
  const el = document.createElement('div')
  el.id = 'film'
  el.innerHTML = `<div class="say" style="opacity:0"></div>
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
const wait = (ms) => page.waitForTimeout(ms)
const caption = (text) => page.evaluate((t) => { const s = document.querySelector('#film .say'); if (t) s.textContent = t; s.style.opacity = t ? 1 : 0 }, text)
const said = [] // {name, at}
// Shows a line as a caption and starts reading it.
async function say(name) {
  await caption(lines[name].text)
  said.push({ name, at: Date.now() / 1000 })
}
// Waits until the line has been read. It ends with the pause the voice took, so
// the next line can follow at once.
async function heard(pause = 0) {
  const { name, at } = said.at(-1)
  await wait(Math.max(0, (at + lines[name].seconds) * 1000 - Date.now()) + pause)
}
// The voice must not claim what the screen does not show.
const shows = (selector, text) =>
  page.waitForFunction(([s, t]) => [...document.querySelectorAll(s)].some((e) => e.innerText.replace(/\s+/g, ' ').includes(t)), [selector, text], { timeout: 60_000 })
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
async function pointAt(locator) {
  const b = await locator.boundingBox()
  await moveTo(b.x + b.width / 2, b.y + b.height / 2)
}
async function click(locator) {
  await pointAt(locator)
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

await page.mouse.move(...mouse)
await cdp.send('Page.startScreencast', { format: 'jpeg', quality: 90, maxWidth: 1920, maxHeight: 1080 })
await wait(1500)
await say('problem')
await heard()
await say('idea')
await heard()
await say('few')
await wait(1200)
await scrollTo('.compare .pick', 16)
await heard(300)

await say('outage')
await click(page.locator('.compare .pick button').first())
await heard()
await shows('.fleets article:first-child .big', '40 of 40')
await say('left')
await click(page.getByRole('button', { name: 'Play again' }))
await pointAt(page.locator('.fleets article').first())
await heard()
await shows('.fleets article:last-child .big', '2 of 40')
await say('right')
await pointAt(page.locator('.fleets article').last())
await heard(300)

await caption('')
await page.evaluate(() => scrollTo({ top: 0, behavior: 'smooth' }))
await wait(900)
await click(page.locator('.hero .button'))
await page.waitForSelector('.accounts')
await say('system')
await wait(500)
await click(page.locator('.accounts button').first())
await shows('.totals', '164 of 164')
await heard()

const launch = page.getByLabel('Launch: One region loses payments')
await say('break')
await scrollTo('.scenarios', 70)
await wait(1500)
await pointAt(launch)
await heard()
await click(launch)
await shows('.waves', '3 servers')
await say('wave')
await scrollTo('.waves', 70)
await heard()
const posterAt = Date.now() / 1000
await say('judge')
await heard()
await say('test')
await heard(300)
await shows('.head', 'rolled back')
await shows('.reason', 'region=ap')
await say('fail')
await heard()
await shows('.legend', 'Stable version 24')
await say('undo')
await scrollTo('.head', 70)
await heard(300)

await caption('')
await click(page.locator('.head a'))
await shows('h2', 'Canary against control')
await wait(400)
await say('record')
await wait(2200)
await page.evaluate(() => scrollBy({ top: 420, behavior: 'smooth' }))
await heard(700)
await page.evaluate(() => (document.querySelector('#film .end').style.opacity = 1))
await wait(600)
await say('end')
await heard(3000)
const end = Date.now() / 1000
await cdp.send('Page.stopScreencast')
await browser.close()

// The browser sends a picture when something changes. Lay them out at a steady
// rate, with each line of speech at the moment its caption appeared.
const start = shots[0].at
const length = end - start
const startOf = (name) => said.find((s) => s.name === name).at - start
// The music turns from tense to calm at this second. That belongs to the undo.
const turn = 71.32
const sound = [
  // The short fades keep the cuts between lines from clicking.
  ...said.map(({ name }, i) => `[${i + 1}]afade=d=0.01,afade=t=out:st=${lines[name].seconds - 0.01}:d=0.01,adelay=${Math.round(startOf(name) * 1000)}[s${i}]`),
  `${said.map((_, i) => `[s${i}]`).join('')}amix=${said.length}:normalize=0,apad=whole_dur=${length},asplit[voice][cue]`,
  `[${said.length + 1}]volume=-6dB,afade=d=0.4,afade=t=out:st=${length - 1.5}:d=1.5[full]`,
  // The music steps back while the voice speaks.
  '[full][cue]sidechaincompress=threshold=0.01:ratio=1.5:attack=200:release=1600[music]',
  '[voice]pan=stereo|c0=c0|c1=c0[speech]',
  '[speech][music]amix=2:normalize=0[sound]',
].join(';')
const ffmpeg = spawn(
  'ffmpeg',
  [
    ...['-loglevel', 'error', '-y', '-f', 'mjpeg', '-framerate', `${fps}`, '-i', '-'],
    ...said.flatMap(({ name }) => ['-ss', `${lines[name].from}`, '-t', `${lines[name].seconds}`, '-i', 'narration.m4a']),
    ...['-ss', `${turn - startOf('undo')}`, '-t', `${length}`, '-i', 'music.m4a'],
    ...['-filter_complex', sound, '-map', '0:v', '-map', '[sound]', '-vf', 'format=yuv420p'],
    ...['-c:v', 'libx264', '-crf', '21', '-c:a', 'aac', '-b:a', '160k', '-movflags', '+faststart', video],
  ],
  { stdio: ['pipe', 'inherit', 'inherit'] },
)
let n = 0
const frames = Math.floor(length * fps)
for (let i = 0; i < frames; i++) {
  while (n + 1 < shots.length && shots[n + 1].at <= start + i / fps) n++
  if (!ffmpeg.stdin.write(shots[n].data)) await once(ffmpeg.stdin, 'drain')
}
ffmpeg.stdin.end()
const [code] = await once(ffmpeg, 'close')
if (code) throw new Error(`ffmpeg ended with ${code}`)
await writeFile(poster, shots.findLast((s) => s.at <= posterAt).data)
const seconds = moving.reduce((sum, [from, to]) => sum + to - from, 0)
const drawn = shots.filter((s) => moving.some(([from, to]) => s.at >= from && s.at <= to)).length
console.log(`${(frames / fps).toFixed(1)} seconds of video, ${Math.round(drawn / seconds)} pictures a second while something moves`)
