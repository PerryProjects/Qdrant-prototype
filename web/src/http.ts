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
  too_large: 'Die Datei ist zu groß (maximal 25 MiB).',
  unsupported_media_type: 'Nur JPEG-, PNG-, WebP- und GIF-Bilder werden unterstützt.',
  not_found: 'Nicht gefunden.',
  invalid_cursor: 'Die Seitennavigation ist ungültig. Bitte lade die Liste neu.',
  invalid_scope: 'Ungültiger Umfang für die Neuindexierung.',
  embedding_unavailable: 'Der Embedding-Dienst ist gerade nicht erreichbar.',
  search_unavailable: 'Die Vektorsuche ist gerade nicht erreichbar.',
  storage_unavailable: 'Der Bildspeicher ist gerade nicht erreichbar.',
  queue_unavailable: 'Die Warteschlange ist gerade nicht erreichbar.',
  model_changed: 'Das Embedding-Modell wurde gewechselt. Die Bilder müssen neu indexiert werden.',
  not_ready: 'Der Dienst ist noch nicht bereit.',
  internal: 'Interner Fehler. Bitte versuche es später erneut.',
}

const NETWORK_MESSAGE = 'Der Server ist nicht erreichbar. Bitte prüfe deine Internetverbindung und versuche es erneut.'

export async function send<T>(path: string, init: RequestInit = {}): Promise<T> {
  let res: Response
  try {
    res = await fetch(`/api/v1${path}`, { credentials: 'same-origin', ...init })
  } catch {
    throw new ApiError(0, 'network', NETWORK_MESSAGE)
  }
  if (res.status === 204) return undefined as T

  let body: any = null
  try {
    body = await res.json()
  } catch {
    // Non-JSON body (e.g. proxy error page); handled below.
  }
  if (!res.ok) {
    const code: string = body?.error?.code ?? 'http_error'
    throw new ApiError(
      res.status,
      code,
      MESSAGES_DE[code] ?? body?.error?.message ?? `Unerwarteter Fehler (HTTP ${res.status}).`,
    )
  }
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
