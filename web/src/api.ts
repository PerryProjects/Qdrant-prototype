import { ApiError, send } from './http'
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
  model: string
  results: SearchHit[]
}

export interface Stats {
  pending: number
  indexed: number
  failed: number
}

// Authenticated request: adds the Bearer header and, on a 401, performs one
// (shared) refresh and retries once. A failed refresh sends the user to /login.
async function authed<T>(path: string, init: RequestInit = {}): Promise<T> {
  const attempt = (token: string) =>
    send<T>(path, { ...init, headers: { ...init.headers, Authorization: `Bearer ${token}` } })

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

export const listImages = (cursor = '', limit = 24) =>
  authed<{ items: ImageItem[]; next_cursor?: string }>(
    `/images?limit=${limit}${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`,
  )

export const getImage = (id: string) => authed<ImageItem>(`/images/${encodeURIComponent(id)}`)

export function uploadImage(file: File) {
  const form = new FormData()
  form.append('file', file)
  return authed<{ id: string; status: ImageStatus; queued: boolean }>('/images', {
    method: 'POST',
    body: form,
  })
}

export const search = (q: string, limit = 24) =>
  authed<SearchResponse>(`/search?q=${encodeURIComponent(q)}&limit=${limit}`)

export const adminStats = () => authed<Stats>('/admin/stats')

export const reindex = (scope: 'unindexed' | 'all') =>
  authed<{ enqueued: number; scope: string }>(`/admin/reindex?scope=${scope}`, { method: 'POST' })
