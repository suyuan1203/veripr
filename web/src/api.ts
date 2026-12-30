import type { HealthResponse, ReviewJob, StreamEvent } from './types'

const API_BASE = (import.meta.env.VITE_API_BASE as string | undefined) ?? ''

export async function fetchHealth(): Promise<HealthResponse> {
  const res = await fetch(`${API_BASE}/healthz`)
  if (!res.ok) {
    throw new Error(`health check failed (${res.status})`)
  }
  return res.json()
}

export async function listReviews(): Promise<ReviewJob[]> {
  const res = await fetch(`${API_BASE}/api/reviews`)
  if (!res.ok) {
    throw new Error(`failed to list reviews (${res.status})`)
  }
  const data = (await res.json()) as { reviews: ReviewJob[] | null }
  return data.reviews ?? []
}

export async function getReview(id: string): Promise<ReviewJob> {
  const res = await fetch(`${API_BASE}/api/reviews/${encodeURIComponent(id)}`)
  if (!res.ok) {
    throw new Error(`failed to load review (${res.status})`)
  }
  return res.json()
}

export async function createReview(repoPath: string, diff?: string): Promise<ReviewJob> {
  const payload: { repo_path: string; diff?: string } = { repo_path: repoPath }
  if (diff && diff.trim() !== '') {
    payload.diff = diff
  }
  const res = await fetch(`${API_BASE}/api/reviews`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(payload),
  })
  if (!res.ok) {
    const errBody = await res.json().catch(() => ({ error: res.statusText }))
    throw new Error((errBody as { error?: string }).error ?? `request failed (${res.status})`)
  }
  return res.json()
}

export function subscribeReviewStream(
  id: string,
  onEvent: (ev: StreamEvent) => void,
  onError?: () => void,
): () => void {
  const es = new EventSource(`${API_BASE}/api/reviews/${encodeURIComponent(id)}/stream`)

  const handle = (raw: MessageEvent<string>) => {
    try {
      const parsed = JSON.parse(raw.data) as StreamEvent
      onEvent(parsed)
      if (parsed.type === 'done') {
        es.close()
      }
    } catch {
      // Ignore malformed frames.
    }
  }

  es.addEventListener('trace', handle as EventListener)
  es.addEventListener('status', handle as EventListener)
  es.addEventListener('done', handle as EventListener)
  es.onerror = () => {
    es.close()
    onError?.()
  }

  return () => es.close()
}
