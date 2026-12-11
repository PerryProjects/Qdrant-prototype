import { ApiError, networkError, send, toApiError } from './http'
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

// E-mail templates of the shared library; visual = false searches by text only.
export function searchTemplates(q: string, { limit = 24, visual = true, signal }: { limit?: number; visual?: boolean; signal?: AbortSignal } = {}) {
  const p = new URLSearchParams({ q, limit: String(limit), visual: String(visual) })
  return authed<TemplateSearchResponse>(`/templates/search?${p}`, { signal })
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
