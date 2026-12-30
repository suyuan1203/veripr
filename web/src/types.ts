export type JobStatus = 'queued' | 'running' | 'completed' | 'failed'

export interface TraceEvent {
  agent_name: string
  step: number
  kind: 'llm' | 'tool' | string
  detail: string
  duration_ms: number
  tokens?: number
}

export interface VerifiedFinding {
  file: string
  line: number
  severity: 'high' | 'medium' | 'low' | string
  category: string
  reason: string
  verify_hint?: string
  status: string
  test_file?: string
  evidence: string
}

export interface Report {
  baseline_test_exit: number
  verified_findings: VerifiedFinding[] | null
  filtered_count: number
  total_tokens: number
  traces: TraceEvent[] | null
}

export interface ReviewJob {
  id: string
  status: JobStatus
  source: 'local' | 'github' | string
  repo: string
  pr_number?: number
  head_sha?: string
  created_at: string
  finished_at?: string
  error?: string
  report?: Report | null
  traces?: TraceEvent[] | null
}

export interface StreamEvent {
  type: 'trace' | 'status' | 'done'
  trace?: TraceEvent
  job?: ReviewJob
}

export interface HealthResponse {
  status: string
  sandbox: string
}
