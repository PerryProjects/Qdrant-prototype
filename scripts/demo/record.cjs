#!/usr/bin/env node
// Records the demo videos of the web UI (login, upload, search, library) with Playwright. Needs a running
// stack, e.g. the Compose stack or `bin/imgsearch serve` + `worker`. The upload scenario wants an empty
// library; the library scenario wants a filled one (about 70 photos: more than two pages).
//
//   BASE=http://localhost:8080 EMAIL=admin@example.com PASSWORD=… IMAGES=docs/demo-images OUT=./demo-videos \
//     node scripts/demo/record.cjs
//
// SCENARIOS=upload,search (default), library or similar selects what is recorded; each writes OUT/<name>.webm. Convert
// them to GIFs with scripts/demo/to-gif.sh. ONLY is a regular expression for the file names the upload scenario
// uses; the upload and search recordings in the README used the first 19 photos:
//   ONLY='^(dog-|car-|tool-|beach-1|bicycle-1|cat-1|food-pizza|mountain-lake|sailboat-1)'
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
    .filter((f) => /\.(jpe?g|png|webp|gif)$/i.test(f) && new RegExp(process.env.ONLY || '').test(f))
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

async function library(page) {
  await page.goto(BASE + '/library')
  await page.waitForSelector('.grid li')
  await page.waitForTimeout(1000)
  // scroll through the first page, then load the next ones
  for (let i = 0; i < 3; i++) {
    await page.mouse.wheel(0, 420)
    await page.waitForTimeout(500)
  }
  for (let more = 0; more < 2; more++) {
    const button = page.locator('button:has-text("Mehr laden")')
    if (!(await button.count())) break
    await button.scrollIntoViewIfNeeded()
    const before = await page.locator('.grid li').count()
    await click(page, button)
    await page.waitForFunction((n) => document.querySelectorAll('.grid li').length > n, before)
    await page.waitForTimeout(600)
    await page.mouse.wheel(0, 500)
    await page.waitForTimeout(600)
  }
  await page.evaluate(() => window.scrollTo({ top: 0, behavior: 'smooth' }))
  await page.waitForTimeout(700)
  // search across the whole library
  await click(page, page.locator('nav a', { hasText: 'Suche' }))
  await page.waitForSelector('#q')
  for (const q of ['Raubvogel', 'a musical instrument', 'something that flies', 'Sonnenuntergang']) {
    await page.fill('#q', '')
    await type(page, '#q', q)
    await click(page, page.locator('button:has-text("Suchen")'))
    await page.waitForURL((u) => u.searchParams.get('q') === q)
    await page.waitForFunction(() => {
      const p = document.querySelector('.status p')
      return p && !/Suche läuft/.test(p.textContent)
    })
    await page.waitForTimeout(1700)
  }
  // the admin page: how many images are indexed, and a re-index of what is missing (nothing)
  await click(page, page.locator('nav a', { hasText: 'Admin' }))
  await page.waitForSelector('.stats')
  await page.waitForTimeout(1100)
  await click(page, page.locator('button:has-text("Nicht indexierte neu indexieren")'))
  await page.waitForSelector('.status p:has-text("eingeplant")')
  await page.waitForTimeout(1500)
}

// Different words, languages and descriptions for the same thing should find the same pictures.
const SIMILAR = [
  ['Hund', 'dog', 'a good boy', 'chien'],
  ['Blume', 'blossom', 'something that blooms', 'fleur'],
  ['Vogel', 'bird', 'oiseau', 'a flying animal with feathers'],
]

async function similar(page) {
  await page.goto(BASE + '/')
  await page.waitForSelector('#q')
  await page.waitForTimeout(800)
  for (const group of SIMILAR) {
    for (const q of group) {
      await page.fill('#q', '')
      await type(page, '#q', q)
      await click(page, page.locator('button:has-text("Suchen")'))
      await page.waitForURL((u) => u.searchParams.get('q') === q)
      await page.waitForFunction(() => {
        const p = document.querySelector('.status p')
        return p && !/Suche läuft/.test(p.textContent)
      })
      await page.waitForTimeout(1500)
    }
    await page.waitForTimeout(400)
  }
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
  const wanted = (process.env.SCENARIOS || 'upload,search').split(',')
  if (wanted.includes('upload')) await scenario(browser, 'upload', upload)
  // sign in once without recording, so the other videos start inside the app
  const state = path.join(OUT, 'state.json')
  const ctx = await browser.newContext({ viewport: SIZE })
  await login(await ctx.newPage())
  await ctx.storageState({ path: state })
  await ctx.close()
  if (wanted.includes('search')) await scenario(browser, 'search', search, state)
  if (wanted.includes('library')) await scenario(browser, 'library', library, state)
  if (wanted.includes('similar')) await scenario(browser, 'similar', similar, state)
  fs.rmSync(state)
  await browser.close()
})().catch((e) => {
  console.error(e)
  process.exit(1)
})
