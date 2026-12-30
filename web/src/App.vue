<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import {
  createReview,
  fetchHealth,
  getReview,
  listReviews,
  subscribeReviewStream,
} from './api'
import type { HealthResponse, ReviewJob, TraceEvent } from './types'

const health = ref<HealthResponse | null>(null)
const serverError = ref('')
const reviews = ref<ReviewJob[]>([])
const selectedId = ref<string | null>(null)
const selectedJob = ref<ReviewJob | null>(null)
const liveTraces = ref<TraceEvent[]>([])
const streaming = ref(false)

const repoPath = ref('../veripr-sample')
const customDiff = ref('')
const showDiffInput = ref(false)
const submitting = ref(false)
const submitError = ref('')

let stopStream: (() => void) | null = null

const displayedTraces = computed<TraceEvent[]>(() => {
  if (liveTraces.value.length > 0) {
    return liveTraces.value
  }
  return selectedJob.value?.report?.traces ?? selectedJob.value?.traces ?? []
})

const verifiedFindings = computed(() => selectedJob.value?.report?.verified_findings ?? [])

const totalTokens = computed(() => {
  if (selectedJob.value?.report?.total_tokens) {
    return selectedJob.value.report.total_tokens
  }
  return displayedTraces.value.reduce((acc, ev) => acc + (ev.tokens ?? 0), 0)
})

function formatDuration(ns: number): string {
  const ms = ns / 1_000_000
  if (ms < 1000) {
    return `${Math.round(ms)} ms`
  }
  return `${(ms / 1000).toFixed(2)} s`
}

function formatTime(iso?: string): string {
  if (!iso) return '-'
  return new Date(iso).toLocaleTimeString()
}

function closeActiveStream() {
  if (stopStream) {
    stopStream()
    stopStream = null
  }
  streaming.value = false
}

async function refreshList() {
  try {
    reviews.value = await listReviews()
    if (!selectedId.value && reviews.value.length > 0) {
      await selectJob(reviews.value[0].id)
    }
  } catch (err) {
    serverError.value = err instanceof Error ? err.message : String(err)
  }
}

async function selectJob(id: string) {
  closeActiveStream()
  selectedId.value = id
  liveTraces.value = []

  try {
    const job = await getReview(id)
    selectedJob.value = job
    liveTraces.value = job.report?.traces ?? job.traces ?? []

    if (job.status === 'queued' || job.status === 'running') {
      streaming.value = true
      const seen = new Set<string>(
        liveTraces.value.map((t) => `${t.agent_name}:${t.step}:${t.kind}:${t.detail}`),
      )

      stopStream = subscribeReviewStream(
        id,
        (ev) => {
          if (ev.type === 'trace' && ev.trace) {
            const key = `${ev.trace.agent_name}:${ev.trace.step}:${ev.trace.kind}:${ev.trace.detail}`
            if (!seen.has(key)) {
              seen.add(key)
              liveTraces.value = [...liveTraces.value, ev.trace]
            }
          } else if (ev.type === 'status' && ev.job) {
            selectedJob.value = ev.job
            syncJobInList(ev.job)
          } else if (ev.type === 'done' && ev.job) {
            selectedJob.value = ev.job
            if (ev.job.report?.traces) {
              liveTraces.value = ev.job.report.traces
            }
            syncJobInList(ev.job)
            streaming.value = false
          }
        },
        () => {
          streaming.value = false
        },
      )
    }
  } catch (err) {
    serverError.value = err instanceof Error ? err.message : String(err)
  }
}

function syncJobInList(updated: ReviewJob) {
  const idx = reviews.value.findIndex((r) => r.id === updated.id)
  if (idx >= 0) {
    reviews.value[idx] = updated
  } else {
    reviews.value = [updated, ...reviews.value]
  }
}

async function handleRunReview() {
  submitError.value = ''
  if (!repoPath.value.trim()) {
    submitError.value = 'Repository path is required.'
    return
  }

  submitting.value = true
  try {
    const created = await createReview(repoPath.value.trim(), customDiff.value)
    reviews.value = [created, ...reviews.value]
    await selectJob(created.id)
  } catch (err) {
    submitError.value = err instanceof Error ? err.message : String(err)
  } finally {
    submitting.value = false
  }
}

onMounted(async () => {
  try {
    health.value = await fetchHealth()
    serverError.value = ''
  } catch {
    serverError.value = 'Cannot reach VeriPR server at localhost:8080. Start `go run ./cmd/server` first.'
  }
  await refreshList()
})

onUnmounted(() => {
  closeActiveStream()
})
</script>

<template>
  <div class="layout">
    <header class="topbar">
      <div class="brand">
        <span class="logo">VeriPR</span>
        <span class="subtitle">Sandboxed Multi-Agent PR Review Dashboard</span>
      </div>
      <div class="status-group">
        <span v-if="health" class="pill pill-ok">
          <span class="dot dot-ok" />
          Server Online · sandbox={{ health.sandbox }}
        </span>
        <span v-else class="pill pill-err">
          <span class="dot dot-err" />
          Server Offline
        </span>
        <button class="btn btn-ghost" @click="refreshList">Refresh</button>
      </div>
    </header>

    <div v-if="serverError" class="banner banner-error">
      {{ serverError }}
    </div>

    <section class="trigger-bar">
      <form class="trigger-form" @submit.prevent="handleRunReview">
        <label class="field">
          <span>Target Go Repo Path</span>
          <input
            v-model="repoPath"
            type="text"
            placeholder="../veripr-sample"
            :disabled="submitting"
          />
        </label>
        <button type="button" class="btn btn-ghost" @click="showDiffInput = !showDiffInput">
          {{ showDiffInput ? 'Hide Custom Diff' : '+ Optional Diff' }}
        </button>
        <button type="submit" class="btn btn-primary" :disabled="submitting">
          {{ submitting ? 'Starting...' : 'Run Sandboxed Review' }}
        </button>
      </form>
      <div v-if="showDiffInput" class="diff-box">
        <textarea
          v-model="customDiff"
          rows="4"
          placeholder="Leave empty to use `git diff HEAD~1` in the target repo..."
        />
      </div>
      <p v-if="submitError" class="inline-error">{{ submitError }}</p>
    </section>

    <main class="workspace">
      <aside class="sidebar">
        <div class="panel-header">
          <h2>Review Runs</h2>
          <span class="muted">{{ reviews.length }}</span>
        </div>
        <div v-if="reviews.length === 0" class="empty-state">
          No review runs yet. Trigger one above or send a GitHub PR webhook.
        </div>
        <ul v-else class="job-list">
          <li
            v-for="job in reviews"
            :key="job.id"
            class="job-item"
            :class="{ active: job.id === selectedId }"
            @click="selectJob(job.id)"
          >
            <div class="job-row">
              <span class="job-repo">{{ job.repo }}</span>
              <span class="badge" :class="`badge-${job.status}`">{{ job.status }}</span>
            </div>
            <div class="job-meta">
              <span>#{{ job.id.slice(0, 8) }} · {{ job.source }}</span>
              <span>{{ formatTime(job.created_at) }}</span>
            </div>
          </li>
        </ul>
      </aside>

      <section class="detail">
        <div v-if="!selectedJob" class="empty-detail">
          Select a review run on the left or start a new sandboxed review.
        </div>

        <template v-else>
          <div class="detail-header">
            <div>
              <h1>{{ selectedJob.repo }}</h1>
              <p class="muted">
                Job <code>{{ selectedJob.id }}</code> · Source: {{ selectedJob.source }}
                <template v-if="selectedJob.pr_number"> · PR #{{ selectedJob.pr_number }}</template>
                · Started {{ formatTime(selectedJob.created_at) }}
              </p>
            </div>
            <span class="badge badge-lg" :class="`badge-${selectedJob.status}`">
              <span v-if="streaming" class="pulse" />
              {{ selectedJob.status }}
            </span>
          </div>

          <div v-if="selectedJob.error" class="banner banner-error">
            <strong>Execution Error:</strong> {{ selectedJob.error }}
          </div>

          <div class="kpi-grid">
            <div class="kpi-card">
              <span class="kpi-label">Verified Bugs</span>
              <span class="kpi-value" :class="{ 'text-danger': verifiedFindings.length > 0 }">
                {{ verifiedFindings.length }}
              </span>
            </div>
            <div class="kpi-card">
              <span class="kpi-label">Filtered Noise</span>
              <span class="kpi-value">{{ selectedJob.report?.filtered_count ?? 0 }}</span>
            </div>
            <div class="kpi-card">
              <span class="kpi-label">Baseline Test Exit</span>
              <span class="kpi-value">
                {{ selectedJob.report ? selectedJob.report.baseline_test_exit : '-' }}
              </span>
            </div>
            <div class="kpi-card">
              <span class="kpi-label">Total Tokens</span>
              <span class="kpi-value">{{ totalTokens.toLocaleString() }}</span>
            </div>
          </div>

          <div class="card-section">
            <div class="panel-header">
              <h2>Sandbox-Verified Findings</h2>
              <span class="muted">{{ verifiedFindings.length }} confirmed</span>
            </div>

            <div
              v-if="selectedJob.status === 'completed' && verifiedFindings.length === 0"
              class="empty-state ok-box"
            >
              No sandbox-verified defects found. Clean PR!
            </div>
            <div v-else-if="verifiedFindings.length === 0" class="empty-state">
              Waiting for sandbox verification results...
            </div>

            <div v-else class="findings-list">
              <article v-for="(f, idx) in verifiedFindings" :key="idx" class="finding-card">
                <div class="finding-top">
                  <span class="badge" :class="`sev-${f.severity}`">{{ f.severity }}</span>
                  <code class="loc">{{ f.file }}:{{ f.line }}</code>
                  <span class="category">{{ f.category }}</span>
                </div>
                <p class="finding-reason">{{ f.reason }}</p>
                <div v-if="f.test_file" class="finding-meta">
                  Reproduction test: <code>{{ f.test_file }}</code>
                </div>
                <div class="evidence-box">
                  <strong>Sandbox Evidence:</strong>
                  <p>{{ f.evidence }}</p>
                </div>
              </article>
            </div>
          </div>

          <div class="card-section">
            <div class="panel-header">
              <h2>
                Execution Trace Timeline
                <span v-if="streaming" class="live-tag">LIVE SSE</span>
              </h2>
              <span class="muted">{{ displayedTraces.length }} events</span>
            </div>

            <div v-if="displayedTraces.length === 0" class="empty-state">
              Waiting for agent events...
            </div>
            <ol v-else class="trace-list">
              <li v-for="(ev, idx) in displayedTraces" :key="idx" class="trace-item">
                <span class="agent-tag" :class="ev.agent_name === 'VerifierAgent' ? 'agent-ver' : 'agent-rev'">
                  {{ ev.agent_name }}
                </span>
                <span class="step-tag">step {{ ev.step }}</span>
                <span class="kind-tag" :class="`kind-${ev.kind}`">{{ ev.kind }}</span>
                <code class="trace-detail">{{ ev.detail }}</code>
                <span class="trace-stats">
                  <template v-if="ev.tokens">{{ ev.tokens.toLocaleString() }} tok · </template>
                  {{ formatDuration(ev.duration_ms) }}
                </span>
              </li>
            </ol>
          </div>
        </template>
      </section>
    </main>
  </div>
</template>
