// Session state. The access token lives in memory only; the refresh token is
// an HttpOnly cookie managed by the browser and the server.
import { reactive } from 'vue'
import { ApiError, jsonBody, send } from './http'

export interface User {
  id: string
  email: string
  role: 'admin' | 'user'
}

interface TokenResponse {
  access_token: string
  user: User
}

export const session = reactive({ token: '', user: null as User | null })

function apply(r: TokenResponse) {
  session.token = r.access_token
  session.user = r.user
}

export function clearSession() {
  session.token = ''
  session.user = null
}

export async function login(email: string, password: string) {
  apply(await send<TokenResponse>('/auth/login', jsonBody({ email, password })))
}

export async function logout() {
  try {
    await send<void>('/auth/logout', { method: 'POST' })
  } catch {
    // The local session is dropped either way.
  }
  clearSession()
}

let inflight: Promise<boolean> | null = null

// Concurrent callers share one request, because the refresh token rotates.
// Resolves false when the server rejects the cookie (session is cleared);
// throws on network/server errors so a flaky connection does not log you out.
export function refreshSession(): Promise<boolean> {
  inflight ??= send<TokenResponse>('/auth/refresh', { method: 'POST' })
    .then((r) => {
      apply(r)
      return true
    })
    .catch((e) => {
      if (e instanceof ApiError && e.status === 401) {
        clearSession()
        return false
      }
      throw e
    })
    .finally(() => {
      inflight = null
    })
  return inflight
}

// Silent login on app start.
export async function restoreSession() {
  try {
    await refreshSession()
  } catch {
    // Backend unreachable: fall through to the login page.
  }
}
