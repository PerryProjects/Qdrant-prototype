import { ApiError, isAbort, jsonBody, networkError, send, toApiError } from './http'
import { clearSession, refreshSession, session } from './session'
import { router } from './router'

export type ImageStatus = 'pending' | 'indexed' | 'failed'

export interface ImageItem {
  id: string
  filename: string
  content_type: string
  size_bytes: number
  status: ImageStatus
  error: string
  created_at: string
  url: string
}

export interface SearchHit {
  id: string
  filename: string
  content_type: string
  score: number
  url: string
}

export interface SearchResponse {
  query: string
  // The English text that was actually searched, when the server translated the query (absent otherwise).
  translated_query?: string
  model: string
  results: SearchHit[]
}

export interface Stats {
  pending: number
  indexed: number
  failed: number
}

// Runs `attempt` with the Bearer token and, on a 401, performs one (shared) refresh and retries once.
// A failed refresh sends the user to /login.
async function withAuth<T>(attempt: (token: string) => Promise<T>): Promise<T> {
  const used = session.token
  try {
    return await attempt(used)
  } catch (e) {
    if (!(e instanceof ApiError) || e.status !== 401) throw e
    // If another request already refreshed in the meantime, just retry.
    if (session.token === used && !(await refreshSession())) {
      clearSession()
      router.replace({ name: 'login', query: { redirect: router.currentRoute.value.fullPath } })
      throw e
    }
    return attempt(session.token)
  }
}

const authed = <T>(path: string, init: RequestInit = {}) =>
  withAuth((token) => send<T>(path, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } }))

export const listImages = (cursor = '', limit = 24) =>
  authed<{ items: ImageItem[]; next_cursor?: string }>(
    `/images?limit=${limit}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`,
  )

export const getImage = (id: string) => authed<ImageItem>(`/images/${encodeURIComponent(id)}`)

export interface UploadResult {
  id: string
  status: ImageStatus
  queued: boolean
}

// Upload via XHR, because fetch reports no upload progress. Goes through the same 401-refresh logic.
export function uploadImage(file: File, onProgress?: (fraction: number) => void): Promise<UploadResult> {
  return withAuth(
    (token) =>
      new Promise<UploadResult>((resolve, reject) => {
        const xhr = new XMLHttpRequest()
        xhr.open('POST', '/api/v1/images')
        xhr.setRequestHeader('Authorization', `Bearer ${token}`)
        xhr.responseType = 'json'
        xhr.upload.onprogress = (e) => e.lengthComputable && onProgress?.(e.loaded / e.total)
        xhr.onerror = () => reject(networkError())
        xhr.onload = () =>
          xhr.status >= 200 && xhr.status < 300 ? resolve(xhr.response) : reject(toApiError(xhr.status, xhr.response))
        const form = new FormData()
        form.append('file', file)
        xhr.send(form)
      }),
  )
}

export interface SearchOptions {
  limit?: number
  like?: string[]
  unlike?: string[]
  signal?: AbortSignal
}

// like/unlike (at most 5 IDs each) refine the query; older backends ignore them.
export function search(q: string, { limit = 24, like = [], unlike = [], signal }: SearchOptions = {}) {
  const p = new URLSearchParams({ q, limit: String(limit) })
  if (like.length) p.set('like', like.slice(0, 5).join(','))
  if (unlike.length) p.set('unlike', unlike.slice(0, 5).join(','))
  return authed<SearchResponse>(`/search?${p}`, { signal })
}

// Images most similar to the given one (without itself). Same response shape as search.
export const similar = (id: string, limit = 24, signal?: AbortSignal) =>
  authed<SearchResponse>(`/images/${encodeURIComponent(id)}/similar?limit=${limit}`, { signal })

// Presigned image URLs expire after ~15 minutes. On an <img> error, fetch a fresh URL once per item and URL.
const renewed = new Set<string>()
export async function renewUrl(item: { id: string; url: string }): Promise<boolean> {
  if (renewed.has(item.url)) return false
  renewed.add(item.url)
  try {
    const fresh = await getImage(item.id)
    if (fresh.url === item.url) return false
    item.url = fresh.url
    return true
  } catch {
    return false
  }
}

export interface Template {
  id: string
  subject: string
  preheader: string
  company: string
  summary: string
  primary_category: string
  categories: string[]
  tags: string[]
  tonality: string[]
  first_cta: string
  published_at?: string
  // Time-limited URL of the desktop screenshot; absent when there is none.
  screenshot_url?: string
}

export interface TemplateHit extends Template {
  excerpt: string
  score: number
  // How many near-duplicates of this template the list left out.
  variants: number
  // Similarity to the template the list is about (similar templates only).
  similarity?: TemplateSimilarity
}

// How similar two templates are: cosines of the texts and of the screenshots (absent when one has none); score is
// their mean, or the text cosine alone.
export interface TemplateSimilarity {
  score: number
  text: number
  image?: number
}

export interface TemplateGroup {
  id: number
  label: string
  size: number
  examples: TemplateHit[]
}

export interface TemplatePage {
  total: number
  results: TemplateHit[]
}

export interface DuplicatesResponse {
  total: number
  groups: { templates: TemplateHit[] }[]
}

export interface TemplateDetail extends Template {
  body: string
  target_audience: string
}

export interface TemplateSearchResponse {
  query: string
  visual: boolean
  results: TemplateHit[]
}

export interface TemplateFilter {
  categories?: string[]
  company?: string
  yearFrom?: number
  yearTo?: number
}

function filterParams(p: URLSearchParams, f: TemplateFilter = {}) {
  for (const c of f.categories ?? []) p.append('category', c)
  if (f.company) p.set('company', f.company)
  if (f.yearFrom) p.set('year_from', String(f.yearFrom))
  if (f.yearTo) p.set('year_to', String(f.yearTo))
  return p
}

// E-mail templates of the shared library; visual = false searches by text only.
export function searchTemplates(
  q: string,
  { limit = 24, visual = true, filter, signal }: { limit?: number; visual?: boolean; filter?: TemplateFilter; signal?: AbortSignal } = {},
) {
  const p = filterParams(new URLSearchParams({ q, limit: String(limit), visual: String(visual) }), filter)
  return authed<TemplateSearchResponse>(`/templates/search?${p}`, { signal })
}

// Templates whose screenshot looks like the picture (a screenshot of an e-mail or any image).
export function searchTemplatesByImage(file: Blob, { limit = 24, filter, signal }: { limit?: number; filter?: TemplateFilter; signal?: AbortSignal } = {}) {
  const p = filterParams(new URLSearchParams({ limit: String(limit) }), filter)
  return withAuth((token) => {
    const form = new FormData()
    form.append('file', file)
    return send<TemplateSearchResponse>(`/templates/search/image?${p}`, {
      method: 'POST',
      body: form,
      signal,
      headers: { Authorization: `Bearer ${token}` },
    })
  })
}

export interface FacetValue {
  value: string
  count: number
}

export interface TemplateFacets {
  categories: FacetValue[]
  companies: FacetValue[]
  years: FacetValue[]
}

export const templateFacets = () => authed<TemplateFacets>('/templates/facets')

// ---- Boards ----

export type ItemKind = 'template' | 'image'

export interface BoardSummary {
  id: string
  name: string
  favorites: boolean
  shared: boolean
  updated_at: string
  items: { kind: ItemKind; id: string }[]
}

export interface Board extends BoardSummary {
  mine: boolean
  templates: TemplateHit[]
  images: ImageItem[]
}

export interface BoardSuggestions {
  templates: TemplateHit[]
  images: SearchHit[]
}

const board = (id: string) => `/boards/${encodeURIComponent(id)}`
const item = (id: string, kind: ItemKind, itemId: string) => `${board(id)}/items/${kind}/${encodeURIComponent(itemId)}`
const sendJSON = (method: string, data: unknown): RequestInit => ({ ...jsonBody(data), method })

export const listBoards = () => authed<{ boards: BoardSummary[] }>('/boards')
export const getBoard = (id: string, signal?: AbortSignal) => authed<Board>(board(id), { signal })
export const createBoard = (name: string) => authed<BoardSummary>('/boards', jsonBody({ name }))
export const updateBoard = (id: string, changes: { name?: string; shared?: boolean }) =>
  authed<BoardSummary>(board(id), sendJSON('PATCH', changes))
export const deleteBoard = (id: string) => authed<void>(board(id), { method: 'DELETE' })
export const addToBoard = (id: string, kind: ItemKind, itemId: string) => authed<void>(item(id, kind, itemId), { method: 'PUT' })
export const removeFromBoard = (id: string, kind: ItemKind, itemId: string) =>
  authed<void>(item(id, kind, itemId), { method: 'DELETE' })

// Streams the board's suggestions (server-sent events over fetch, because EventSource cannot send the bearer token).
// onSuggestions runs for the first state and after every change of the board. The server ends the stream when the
// access token expires; then it reconnects with a fresh one. Resolves when the board is gone or signal aborts.
export async function streamSuggestions(
  id: string,
  onSuggestions: (s: BoardSuggestions) => void,
  signal: AbortSignal,
  onError: (message: string) => void = () => {},
): Promise<void> {
  let failures = 0
  while (!signal.aborted) {
    try {
      const res = await withAuth(async (token) => {
        const r = await fetch(`/api/v1${board(id)}/suggestions/stream`, { headers: { Authorization: `Bearer ${token}` }, signal })
        if (!r.ok) throw toApiError(r.status, await r.json().catch(() => null))
        return r
      })
      failures = 0
      const reader = res.body!.pipeThrough(new TextDecoderStream()).getReader()
      let buf = ''
      for (;;) {
        const { value, done } = await reader.read()
        if (done) break
        buf += value
        let end: number
        while ((end = buf.indexOf('\n\n')) >= 0) {
          const block = buf.slice(0, end)
          buf = buf.slice(end + 2)
          const event = /^event: (.*)$/m.exec(block)?.[1]
          const data = /^data: (.*)$/m.exec(block)?.[1]
          if (event === 'deleted') return
          if (event === 'suggestions' && data) onSuggestions(JSON.parse(data))
          if (event === 'failed' && data) onError(toApiError(503, JSON.parse(data)).message)
        }
      }
    } catch (e) {
      if (isAbort(e) || signal.aborted) return
      if (e instanceof ApiError && (e.status === 404 || e.status === 401)) return onError(e.message)
      failures++
      onError(e instanceof Error ? e.message : String(e))
    }
    // Reconnect at once after a normal end (token expiry), with growing pauses after failures.
    if (failures) await new Promise((r) => setTimeout(r, Math.min(30_000, 1000 * 2 ** failures)))
  }
}

export const getTemplate = (id: string, signal?: AbortSignal) =>
  authed<TemplateDetail>(`/templates/${encodeURIComponent(id)}`, { signal })

const tpl = (id: string) => `/templates/${encodeURIComponent(id)}`
const page = (limit: number, offset: number) => new URLSearchParams({ limit: String(limit), offset: String(offset) })

export const similarTemplates = (id: string, limit = 12, signal?: AbortSignal) =>
  authed<TemplateSearchResponse>(`${tpl(id)}/similar?limit=${limit}`, { signal })

export const compareTemplates = (a: string, b: string, signal?: AbortSignal) =>
  authed<TemplateSimilarity>(`${tpl(a)}/compare/${encodeURIComponent(b)}`, { signal })

// Groups and near-duplicates come from `imgsearch templates analyse`; empty before it ran.
export const templateGroups = (signal?: AbortSignal) => authed<{ groups: TemplateGroup[] }>('/templates/groups', { signal })

export const templateGroup = (id: number, { limit = 24, offset = 0, signal }: { limit?: number; offset?: number; signal?: AbortSignal } = {}) =>
  authed<TemplatePage>(`/templates/groups/${id}?${page(limit, offset)}`, { signal })

export const templateDuplicates = ({ limit = 24, offset = 0, signal }: { limit?: number; offset?: number; signal?: AbortSignal } = {}) =>
  authed<DuplicatesResponse>(`/templates/duplicates?${page(limit, offset)}`, { signal })

export const adminStats = () => authed<Stats>('/admin/stats')

export const reindex = (scope: 'unindexed' | 'all') =>
  authed<{ enqueued: number; scope: string }>(`/admin/reindex?scope=${scope}`, { method: 'POST' })
