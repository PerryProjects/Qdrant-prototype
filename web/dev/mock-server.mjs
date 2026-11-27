// Dependency-free mock of the Go backend (API contract v1) for UI development.
//   node dev/mock-server.mjs            -> http://127.0.0.1:8080 (also serves ../dist with SPA fallback)
//   MOCK_TOKEN_TTL=5 node ...           -> access tokens expire after 5 s (exercises silent refresh)
//   MOCK_INDEX_MS=3000                  -> time until pending images become indexed/failed
import http from 'node:http'
import { randomUUID, createHash } from 'node:crypto'
import { readFile } from 'node:fs/promises'
import { extname, join, normalize } from 'node:path'
import { fileURLToPath } from 'node:url'

const PORT = Number(process.env.PORT ?? 8080)
const TTL = Number(process.env.MOCK_TOKEN_TTL ?? 900)
const INDEX_MS = Number(process.env.MOCK_INDEX_MS ?? 3000)
const DIST = fileURLToPath(new URL('../dist', import.meta.url))
const ALLOWED = ['image/jpeg', 'image/png', 'image/webp', 'image/gif']
const MAX_BYTES = 25 * 1024 * 1024
const MODEL = 'siglip2-base-patch16-256 (mock)'

const users = [
  { id: randomUUID(), email: 'admin@example.com', password: 'admin12345', role: 'admin' },
  { id: randomUUID(), email: 'user@example.com', password: 'user12345', role: 'user' },
]
const accessTokens = new Map() // token -> { user, exp }
const refreshTokens = new Map() // token -> user
const images = [] // newest first

const words = ['Hund Strand', 'rotes Auto', 'Berge Schnee', 'Katze Sofa', 'Stadt Nacht', 'Blumen Wiese']
function seed(n) {
  for (let i = 0; i < n; i++) {
    images.push(makeImage(`${words[i % words.length].replace(' ', '_').toLowerCase()}_${i + 1}.jpg`, 120_000 + i * 7919, 'image/jpeg', 'indexed', Date.now() - i * 3_600_000))
  }
}
function makeImage(filename, size, type, status, ts = Date.now()) {
  return { id: randomUUID(), filename, content_type: type, size_bytes: size, status, error: '', created_at: new Date(ts).toISOString() }
}
function view(img, host) {
  return { ...img, url: `http://${host}/mock-img/${img.id}.svg` }
}
function settle(img) {
  setTimeout(() => {
    const bad = img.filename.includes('bad')
    img.status = bad ? 'failed' : 'indexed'
    img.error = bad ? 'Bild konnte nicht dekodiert werden (Mock)' : ''
  }, INDEX_MS)
}

const hash = (s) => createHash('sha1').update(s).digest().readUInt32BE(0)
function score(q, img) {
  const base = 0.05 + (hash(q.toLowerCase() + img.id) % 1000) / 4000
  const hit = q.toLowerCase().split(/\s+/).some((w) => w.length > 2 && img.filename.toLowerCase().includes(w))
  return Math.round((base + (hit ? 0.3 : 0)) * 1000) / 1000
}
function svg(img) {
  const h = hash(img.id) % 360
  const label = img.filename.replace(/[<>&"]/g, '')
  return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 320"><defs><linearGradient id="g" x1="0" y1="0" x2="1" y2="1"><stop offset="0" stop-color="hsl(${h},70%,60%)"/><stop offset="1" stop-color="hsl(${(h + 70) % 360},70%,35%)"/></linearGradient></defs><rect width="320" height="320" fill="url(#g)"/><text x="160" y="170" text-anchor="middle" font-family="sans-serif" font-size="20" fill="#fff">${label}</text></svg>`
}

const json = (res, status, body, headers = {}) => {
  res.writeHead(status, { 'Content-Type': 'application/json', 'Cache-Control': 'no-store', ...headers })
  res.end(body === undefined ? undefined : JSON.stringify(body))
}
const fail = (res, status, code, message, headers) => json(res, status, { error: { code, message } }, headers)

const cookieOpts = 'HttpOnly; SameSite=Strict; Path=/api/v1/auth'
function issue(res, user, status = 200) {
  const access = randomUUID()
  accessTokens.set(access, { user, exp: Date.now() + TTL * 1000 })
  const refresh = randomUUID()
  refreshTokens.set(refresh, user)
  json(res, status, {
    access_token: access, token_type: 'Bearer', expires_in: TTL,
    user: { id: user.id, email: user.email, role: user.role },
  }, { 'Set-Cookie': `refresh_token=${refresh}; Max-Age=604800; ${cookieOpts}` })
}
const cookieOf = (req) => /(?:^|;\s*)refresh_token=([^;]+)/.exec(req.headers.cookie ?? '')?.[1]

const readBody = (req) => new Promise((resolve) => {
  const chunks = []
  req.on('data', (c) => chunks.push(c))
  req.on('end', () => resolve(Buffer.concat(chunks)))
})

async function api(req, res, url) {
  const route = `${req.method} ${url.pathname.replace('/api/v1', '')}`
  const host = req.headers.host

  if (route === 'POST /auth/login') {
    const { email, password } = JSON.parse((await readBody(req)).toString() || '{}')
    const user = users.find((u) => u.email === email && u.password === password)
    return user ? issue(res, user) : fail(res, 401, 'invalid_credentials', 'E-Mail oder Passwort ist falsch.')
  }
  if (route === 'POST /auth/refresh') {
    const token = cookieOf(req)
    const user = token && refreshTokens.get(token)
    if (!user) return fail(res, 401, 'invalid_refresh_token', 'Kein gültiges Refresh-Token.')
    refreshTokens.delete(token) // rotation: the old token is single-use
    return issue(res, user)
  }
  if (route === 'POST /auth/logout') {
    refreshTokens.delete(cookieOf(req))
    return json(res, 204, undefined, { 'Set-Cookie': `refresh_token=; Max-Age=0; ${cookieOpts}` })
  }

  const bearer = /^Bearer (.+)$/.exec(req.headers.authorization ?? '')?.[1]
  const tok = bearer && accessTokens.get(bearer)
  if (!tok || tok.exp < Date.now()) return fail(res, 401, 'unauthorized', 'Token fehlt oder ist abgelaufen.')
  const user = tok.user

  if (route === 'GET /auth/me') return json(res, 200, { id: user.id, email: user.email, role: user.role })

  if (route === 'POST /images') {
    const body = await readBody(req)
    if (body.length > MAX_BYTES) return fail(res, 413, 'too_large', 'Datei zu groß.')
    const head = body.subarray(0, 1024).toString('latin1')
    const filename = /filename="([^"]*)"/.exec(head)?.[1]
    const type = /Content-Type:\s*([^\r\n]+)/i.exec(head)?.[1]
    if (!filename) return fail(res, 400, 'invalid_input', 'Feld "file" fehlt.')
    if (!ALLOWED.includes(type)) return fail(res, 415, 'unsupported_media_type', `Dateityp ${type} wird nicht unterstützt.`)
    const img = makeImage(filename, body.length, type, 'pending')
    images.unshift(img)
    settle(img)
    return json(res, 202, { id: img.id, status: 'pending', queued: true })
  }
  if (route === 'GET /images') {
    const limit = Math.min(100, Math.max(1, Number(url.searchParams.get('limit')) || 24))
    const cursor = url.searchParams.get('cursor')
    const start = cursor ? Number(Buffer.from(cursor, 'base64url').toString()) : 0
    if (!Number.isInteger(start) || start < 0) return fail(res, 400, 'invalid_input', 'Ungültiger Cursor.')
    const end = start + limit
    return json(res, 200, {
      items: images.slice(start, end).map((i) => view(i, host)),
      ...(end < images.length && { next_cursor: Buffer.from(String(end)).toString('base64url') }),
    })
  }
  const one = /^GET \/images\/([\w-]+)$/.exec(route)
  if (one) {
    const img = images.find((i) => i.id === one[1])
    return img ? json(res, 200, view(img, host)) : fail(res, 404, 'not_found', 'Bild nicht gefunden.')
  }
  if (route === 'GET /search') {
    const q = (url.searchParams.get('q') ?? '').trim()
    if (!q || q.length > 500) return fail(res, 400, 'invalid_input', 'Die Suchanfrage muss 1 bis 500 Zeichen lang sein.')
    const limit = Math.min(100, Math.max(1, Number(url.searchParams.get('limit')) || 24))
    const results = images.filter((i) => i.status === 'indexed')
      .map((i) => ({ id: i.id, filename: i.filename, content_type: i.content_type, score: score(q, i), url: view(i, host).url }))
      .sort((a, b) => b.score - a.score).slice(0, limit)
    return json(res, 200, { query: q, model: MODEL, results })
  }

  if (route.includes(' /admin/')) {
    if (user.role !== 'admin') return fail(res, 403, 'forbidden', 'Nur für Administratoren.')
    if (route === 'GET /admin/stats') {
      const n = (s) => images.filter((i) => i.status === s).length
      return json(res, 200, { pending: n('pending'), indexed: n('indexed'), failed: n('failed') })
    }
    if (route === 'POST /admin/reindex') {
      const scope = url.searchParams.get('scope')
      if (scope !== 'unindexed' && scope !== 'all') return fail(res, 400, 'invalid_input', 'scope muss unindexed oder all sein.')
      const todo = images.filter((i) => scope === 'all' || i.status !== 'indexed')
      todo.forEach((i) => { i.status = 'pending'; i.error = ''; settle(i) })
      return json(res, 202, { enqueued: todo.length, scope })
    }
  }
  return fail(res, 404, 'not_found', 'Unbekannter Endpunkt.')
}

const types = { '.html': 'text/html; charset=utf-8', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml' }
async function statics(res, pathname) {
  const rel = normalize(pathname).replace(/^(\.\.[/\\])+/, '')
  const file = join(DIST, rel === '/' ? 'index.html' : rel)
  const target = file.startsWith(DIST) && extname(file) ? file : join(DIST, 'index.html') // SPA fallback
  try {
    res.writeHead(200, { 'Content-Type': types[extname(target)] ?? 'application/octet-stream' })
    res.end(await readFile(target))
  } catch {
    res.writeHead(404).end('dist/ fehlt: erst "npm run build" ausführen oder Vite-Dev-Server nutzen.')
  }
}

http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://localhost')
  try {
    if (url.pathname === '/healthz') return json(res, 200, { status: 'ok' })
    if (url.pathname.startsWith('/api/v1/')) return await api(req, res, url)
    const m = /^\/mock-img\/([\w-]+)\.svg$/.exec(url.pathname)
    if (m) {
      const img = images.find((i) => i.id === m[1])
      if (!img) return res.writeHead(404).end()
      res.writeHead(200, { 'Content-Type': 'image/svg+xml' })
      return res.end(svg(img))
    }
    await statics(res, url.pathname)
  } catch (e) {
    console.error(e)
    if (!res.headersSent) fail(res, 500, 'internal', 'Interner Fehler im Mock.')
  }
}).listen(PORT, '127.0.0.1', () => console.log(`mock backend on http://127.0.0.1:${PORT} (token ttl ${TTL}s)`))

seed(30)
