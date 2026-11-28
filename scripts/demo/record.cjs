#!/usr/bin/env node
// Records the demo videos of the web UI (login, upload, search) with Playwright. Needs a running stack
// with an empty library, e.g. the Compose stack or `bin/imgsearch serve` + `worker`.
//
//   BASE=http://localhost:8080 EMAIL=admin@example.com PASSWORD=… IMAGES=docs/demo-images OUT=./demo-videos \
//     node scripts/demo/record.cjs
//
// Output: OUT/upload.webm and OUT/search.webm. Convert them to GIFs with scripts/demo/to-gif.sh.
const { chromium } = require('playwright')
const fs = require('fs')
const path = require('path')

const BASE = process.env.BASE || 'http://localhost:8080'
const EMAIL = process.env.EMAIL || 'admin@example.com'
const PASSWORD = process.env.PASSWORD
const IMAGES = process.env.IMAGES
const OUT = process.env.OUT || 'demo-videos'
const SIZE = { width: 960, height: 700 }
if (!PASSWORD || !IMAGES) {
  console.error('set PASSWORD and IMAGES (directory with the demo images)')
  process.exit(2)
}

// A visible mouse pointer (Playwright videos do not draw one).
const POINTER = `
  addEventListener('DOMContentLoaded', () => {
    const d = document.createElement('div')
    d.style.cssText = 'position:fixed;z-index:99999;width:18px;height:18px;border-radius:50%;' +
      'background:rgba(255,80,40,.55);border:2px solid #fff;box-shadow:0 0 4px #0008;pointer-events:none;' +
      'transform:translate(-50%,-50%);left:-50px;top:-50px'
    document.body.appendChild(d)
    addEventListener('mousemove', (e) => { d.style.left = e.clientX + 'px'; d.style.top = e.clientY + 'px' }, true)
  })`

async function click(page, locator) {
  const box = await locator.boundingBox()
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2, { steps: 18 })
  await page.waitForTimeout(150)
  await locator.click()
}

async function type(page, selector, text) {
  await click(page, page.locator(selector))
  await page.keyboard.type(text, { delay: 45 })
}

async function login(page) {
  await page.goto(BASE + '/login')
  await page.waitForSelector('#email')
  await page.waitForTimeout(600)
  await type(page, '#email', EMAIL)
  await type(page, '#password', PASSWORD)
  await click(page, page.locator('button[type=submit]'))
  await page.waitForURL(BASE + '/')
  await page.waitForTimeout(700)
}

async function scenario(browser, name, fn, storageState) {
  const ctx = await browser.newContext({
    viewport: SIZE,
    recordVideo: { dir: OUT, size: SIZE },
    storageState,
  })
  await ctx.addInitScript(POINTER)
  const page = await ctx.newPage()
  const video = page.video()
  await fn(page)
  await ctx.close()
  fs.renameSync(await video.path(), path.join(OUT, name + '.webm'))
  console.log('recorded', name)
}

async function upload(page) {
  await login(page)
  await click(page, page.locator('nav a', { hasText: 'Hochladen' }))
  await page.waitForSelector('#files')
  await page.waitForTimeout(800)
  const files = fs
    .readdirSync(IMAGES)
    .filter((f) => /\.(jpe?g|png|webp|gif)$/i.test(f))
    .sort()
    .map((f) => path.join(IMAGES, f))
  await page.setInputFiles('#files', files)
  // wait until every row is done
  await page.waitForFunction(
    (n) => [...document.querySelectorAll('.file-row')].filter((r) => /indexiert/.test(r.textContent)).length >= n,
    files.length,
    { timeout: 60000 },
  )
  await page.waitForTimeout(1500)
  await click(page, page.locator('nav a', { hasText: 'Bibliothek' }))
  await page.waitForSelector('.grid li')
  await page.waitForTimeout(2200)
}

async function search(page) {
  // already signed in (stored refresh cookie): the app restores the session silently
  await page.goto(BASE + '/')
  await page.waitForSelector('#q')
  await page.waitForTimeout(800)
  for (const q of ['ein Hund am Strand', 'red sport car', 'Werkzeug', 'Elefant']) {
    await page.fill('#q', '')
    await type(page, '#q', q)
    await page.waitForTimeout(300)
    await click(page, page.locator('button:has-text("Suchen")'))
    await page.waitForURL((u) => u.searchParams.get('q') === q)
    await page.waitForFunction(() => {
      const p = document.querySelector('.status p')
      return p && !/Suche läuft/.test(p.textContent)
    })
    await page.waitForTimeout(2400)
  }
}

;(async () => {
  fs.mkdirSync(OUT, { recursive: true })
  const browser = await chromium.launch()
  await scenario(browser, 'upload', upload)
  // sign in once without recording, so the search video starts on the search page
  const state = path.join(OUT, 'state.json')
  const ctx = await browser.newContext({ viewport: SIZE })
  await login(await ctx.newPage())
  await ctx.storageState({ path: state })
  await ctx.close()
  await scenario(browser, 'search', search, state)
  fs.rmSync(state)
  await browser.close()
})().catch((e) => {
  console.error(e)
  process.exit(1)
})
