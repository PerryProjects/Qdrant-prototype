// Low-level JSON helper shared by api.ts and session.ts (no auth logic here).

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
  ) {
    super(message)
  }
}

// Per-file upload limit of the backend (http.max_upload_bytes, default 25 MiB). The server enforces it;
// the client only checks early to give a faster, clearer message.
export const MAX_UPLOAD_MIB = 25

// The API returns stable machine-readable codes; the UI language is German, so known codes are
// translated here. Unknown codes fall back to the server's (English) message.
const MESSAGES_DE: Record<string, string> = {
  invalid_credentials: 'E-Mail oder Passwort ist falsch.',
  invalid_refresh_token: 'Die Sitzung ist abgelaufen. Bitte melde dich erneut an.',
  token_expired: 'Die Sitzung ist abgelaufen. Bitte melde dich erneut an.',
  unauthorized: 'Bitte melde dich an.',
  forbidden: 'Dafür fehlt dir die Berechtigung.',
  rate_limited: 'Zu viele Versuche. Bitte warte eine Minute und versuche es erneut.',
  invalid_input: 'Die Eingabe ist ungültig.',
  empty_file: 'Die Datei ist leer.',
  too_large: `Die Datei ist zu groß (höchstens ${MAX_UPLOAD_MIB} MiB pro Bild).`,
  unsupported_media_type: 'Nur JPEG-, PNG-, WebP- und GIF-Bilder werden unterstützt.',
  not_found: 'Nicht gefunden.',
  invalid_cursor: 'Die Seitennavigation ist ungültig. Bitte lade die Liste neu.',
  invalid_scope: 'Ungültiger Umfang für die Neuindexierung.',
  embedding_unavailable: 'Der Embedding-Dienst ist gerade nicht erreichbar.',
  search_unavailable: 'Die Vektorsuche ist gerade nicht erreichbar.',
  storage_unavailable: 'Der Bildspeicher ist gerade nicht erreichbar.',
  queue_unavailable: 'Die Warteschlange ist gerade nicht erreichbar.',
  model_changed: 'Das Embedding-Modell wurde gewechselt. Die Bilder müssen neu indexiert werden.',
  templates_unavailable: 'Die Vorlagensuche ist auf dem Server nicht eingerichtet.',
  not_ready: 'Der Dienst ist noch nicht bereit.',
  internal: 'Interner Fehler. Bitte versuche es später erneut.',
}

const NETWORK_MESSAGE = 'Der Server ist nicht erreichbar. Bitte prüfe deine Internetverbindung und versuche es erneut.'

export function isAbort(e: unknown): boolean {
  return e instanceof DOMException && e.name === 'AbortError'
}

// Turns a non-2xx response (status + parsed JSON body or null) into an ApiError with a German message.
export function toApiError(status: number, body: any): ApiError {
  const code: string = body?.error?.code ?? (status === 413 ? 'too_large' : status === 415 ? 'unsupported_media_type' : 'http_error')
  return new ApiError(status, code, MESSAGES_DE[code] ?? body?.error?.message ?? `Unerwarteter Fehler (HTTP ${status}).`)
}

export const networkError = () => new ApiError(0, 'network', NETWORK_MESSAGE)

export async function send<T>(path: string, init: RequestInit = {}): Promise<T> {
  let res: Response
  try {
    res = await fetch(`/api/v1${path}`, { credentials: 'same-origin', ...init })
  } catch (e) {
    if (isAbort(e)) throw e
    throw networkError()
  }
  if (res.status === 204) return undefined as T

  let body: any = null
  try {
    body = await res.json()
  } catch (e) {
    if (isAbort(e)) throw e
    // Non-JSON body (e.g. proxy error page); handled below.
  }
  if (!res.ok) throw toApiError(res.status, body)
  return body as T
}

export function jsonBody(data: unknown): RequestInit {
  return {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(data),
  }
}

export function errorText(e: unknown): string {
  return e instanceof Error ? e.message : 'Unbekannter Fehler.'
}
