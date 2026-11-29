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
export interface ConflictCase {
  id: string
  status: string
  reason: string
  revision: number
  a: ConflictSide
  b: ConflictSide
}
interface Scan { id: string; status: string; processed: number; total: number; error?: string }
interface Overview { scope: { enabled: boolean; active: string }; scans: Scan[]; cases: ConflictCase[]; total: number }
interface Decision { actor: string; revision: number; action: ConflictAction; created_at: string }

const base = (kb: string) => `/api/v1/knowledge-bases/${encodeURIComponent(kb)}`
export const conflicts = (kb: string, page: number) => get<{ data: Overview }>(`${base(kb)}/conflicts?page=${page}`)
export const startScan = (kb: string) => post(`${base(kb)}/conflict-scans`)
export const enableScans = (kb: string, enabled: boolean) => put(`${base(kb)}/conflict-scans/settings`, { enabled })
const decisions = (kb: string, id: string) => `${base(kb)}/conflicts/${encodeURIComponent(id)}/decisions`
export const decide = (kb: string, item: ConflictCase, action: ConflictAction) => post(decisions(kb, item.id), { action, revision: item.revision })
export const history = (kb: string, id: string) => get<{ data: Decision[] }>(decisions(kb, id))
