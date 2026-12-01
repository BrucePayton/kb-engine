import { get, post, put } from '@/utils/request'

export type ConflictAction = 'keep_a' | 'keep_b' | 'no_conflict' | 'undo'
export interface ConflictSide {
  id: string
  kind: string
  title: string
  document: string
  slug?: string
  condition: string
  conclusion: string
  quote: string
  start: number
  end: number
}
interface Citation { evidence: string; quote: string; source_id: string; version: string; start: number; end: number }
interface Finding { state: string; reason: string; citations: Citation[] }
interface Suggestion { action: ConflictAction; reason: string; scope: string; citations: Citation[] }
export interface ConflictGroup { id: string; topic: string; cases: ConflictCase[] }
export interface ConflictCase {
  details?: {
    proof?: { checks?: Record<string, Finding>; suggestion?: Suggestion; confidence?: { score: number; reason: string } }
    recall?: string[]
    reconciliation?: string
  }
  group_id: string
  suggestion_id?: string
  id: string
  status: string
  reason: string
  revision: number
  a: ConflictSide
  b: ConflictSide
}
interface Comparison { pair: string; quotes: string[]; outcome: string; recall: string[]; reason: string }
interface Scan { id: string; status: string; processed: number; total: number; error?: string; diagnostics?: { candidates: number; truncated: number; insufficient: number; uncovered: number; comparisons?: Comparison[] } }
interface Overview { scope: { enabled: boolean; active: string }; scans: Scan[]; cases: ConflictCase[]; total: number }
interface Decision { actor: string; revision: number; action: ConflictAction; created_at: string }

const base = (kb: string) => `/api/v1/knowledge-bases/${encodeURIComponent(kb)}`
export const conflicts = (kb: string, page: number) => get<{ data: Overview }>(`${base(kb)}/conflicts?page=${page}`)
export const startScan = (kb: string) => post(`${base(kb)}/conflict-scans`)
export const enableScans = (kb: string, enabled: boolean) => put(`${base(kb)}/conflict-scans/settings`, { enabled })
const decisions = (kb: string, id: string) => `${base(kb)}/conflicts/${encodeURIComponent(id)}/decisions`
export const decide = (kb: string, item: ConflictCase, action: ConflictAction) => post(decisions(kb, item.id), { action, revision: item.revision })
export const history = (kb: string, id: string) => get<{ data: Decision[] }>(decisions(kb, id))

export const conflictGroups = (kb: string, page: number, topic = '') => get<{ data: { groups: ConflictGroup[]; total: number; topics: { name: string; groups: number }[] } }>(`${base(kb)}/conflict-groups?page=${page}&topic=${encodeURIComponent(topic)}`)
export function adoptSuggestions(kb: string, group: string, cases: ConflictCase[]) {
  const members = cases.map(c => ({ case_id: c.id, revision: c.revision, suggestion_id: c.suggestion_id }))
  return post(`${base(kb)}/conflict-groups/${encodeURIComponent(group)}/adoptions`, { members })
}

export const scanReport = (kb: string, id: string) => get<{ data: Scan }>(`${base(kb)}/conflict-scans/${encodeURIComponent(id)}`)
export const sourcePreview = (kb: string, id: string) => get<{ data: { a: string; b: string } }>(`${base(kb)}/conflicts/${encodeURIComponent(id)}/preview`)
