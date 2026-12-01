<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { scanReport, sourcePreview, adoptSuggestions, conflictGroups, type ConflictGroup, conflicts, decide, enableScans, history, startScan, type ConflictCase, type ConflictSide } from '@/api/knowledge-base/conflicts'
import { get } from '@/utils/request'

const props = defineProps<{ kb: string; editable: boolean }>()
const emit = defineEmits<{ source: [id: string]; wiki: [slug: string] }>()
const { t, n } = useI18n()
const data = ref<Awaited<ReturnType<typeof conflicts>>['data']>()
const historyRows = ref<Awaited<ReturnType<typeof history>>['data']>()
const faq = ref<{ standard_question: string; answers: string[] }>()
const historyId = ref('')
const busy = ref(false)
const page = ref(1)
const grouped = ref(false)
const topic = ref('')
const groupPage = ref<Awaited<ReturnType<typeof conflictGroups>>['data']>()
const sections = computed(() => grouped.value ? groupPage.value?.groups : [{ id: '', topic: '', cases: data.value?.cases || [] }])
const total = computed(() => grouped.value ? groupPage.value?.total || 0 : data.value?.total || 0)
const suggested = (group: ConflictGroup) => group.cases.filter(c => c.status === 'pending' && c.suggestion_id)
function toggleGroups() {
  grouped.value = !grouped.value
  page.value = 1
  void refresh()
}
const report = ref<Awaited<ReturnType<typeof scanReport>>['data']>()
const preview = ref<{ id: string; a: string; b: string }>()
async function inspectSources(id: string) {
  await act(async () => { preview.value = { id, ...(await sourcePreview(props.kb, id)).data } })
}
async function inspectScan(id: string) {
  await act(async () => { report.value = (await scanReport(props.kb, id)).data })
}
const latest = computed(() => data.value?.scans?.[0])
const errorMessage = ref('')
let generation = 0
let timer: ReturnType<typeof setTimeout>
let mounted = true
async function refresh() {
  clearTimeout(timer)
  const request = ++generation
  try {
    const [result, groups] = await Promise.all([conflicts(props.kb, grouped.value ? 1 : page.value), grouped.value ? conflictGroups(props.kb, page.value, topic.value) : undefined])
    if (mounted && request === generation) { data.value = result.data; groupPage.value = groups?.data; errorMessage.value = '' }
  } catch (error: any) {
    if (mounted && request === generation) errorMessage.value = error.message || t('error.networkError')
  } finally {
    if (mounted && request === generation && (data.value?.scope.active || data.value?.scope.enabled))
      timer = setTimeout(refresh, data.value?.scope.active ? 3000 : 30000)
  }
}
async function act(work: () => Promise<unknown>) {
  busy.value = true
  try { await work() } catch (error: any) { MessagePlugin.error(error.message || t('error.networkError')) }
  finally { busy.value = false; if (mounted) await refresh() }
}
async function showHistory(item: ConflictCase) {
  await act(async () => { historyRows.value = (await history(props.kb, item.id)).data; historyId.value = item.id })
}
function source(side: ConflictSide) {
  if (side.slug) emit('wiki', side.slug)
  else if (side.kind === 'faq') void act(async () => {
    const res = await get(`/api/v1/chunks/by-id/${encodeURIComponent(side.id)}`)
    faq.value = res.data.metadata
  })
  else emit('source', side.document)
}
onMounted(refresh)
onUnmounted(() => { mounted = false; clearTimeout(timer) })
</script>

<template>
  <section class="conflict-list">
    <header>
      <t-button v-if="editable" :disabled="busy || !!data?.scope.active" @click="act(() => startScan(kb))">{{ t('conflict.scan') }}</t-button>
      <t-checkbox v-if="editable && data" :checked="data.scope.enabled" :disabled="busy" @change="(v: boolean) => act(() => enableScans(kb, Boolean(v)))">{{ t('conflict.auto') }}</t-checkbox>
      <t-button variant="outline" :disabled="busy" @click="toggleGroups">{{ t(grouped ? 'conflict.atomic' : 'conflict.groups') }}</t-button>
      <t-button variant="text" :disabled="busy" @click="refresh">{{ t('conflict.refresh') }}</t-button>
      <t-select v-if="grouped" v-model="topic" clearable :placeholder="t('conflict.groups')" style="max-width: 260px" @change="() => { page = 1; refresh() }">
        <t-option v-for="row in groupPage?.topics" :key="row.name" :label="row.name + ' (' + row.groups + ')'" :value="row.name" />
      </t-select>
    </header>
    <t-alert v-if="errorMessage" theme="error" :message="errorMessage" />
    <p v-if="latest">{{ t('conflict.last') }} · {{ t('conflict.' + latest.status) }} · {{ latest.processed }} / {{ latest.total }} <span v-if="latest.error">{{ latest.error }}</span></p>
    <p v-if="data && !data.total">{{ t('conflict.empty') }}</p>
    <p v-if="latest?.diagnostics">{{ t('conflict.counts', latest.diagnostics) }}
      <t-button size="small" variant="text" @click="inspectScan(latest.id)">{{ t('conflict.diagnostics') }}</t-button>
    </p>
    <t-dialog :visible="!!report" :header="t('conflict.diagnostics')" :footer="false" @close="report = undefined">
      <details v-for="pair in report?.diagnostics?.comparisons" :key="pair.pair">
        <summary>{{ t('conflict.' + pair.outcome) }} · {{ pair.reason }}</summary>
        <p>{{ pair.recall.map(key => t('conflict.' + key)).join(' · ') }}</p>
        <blockquote v-for="(quote, i) in pair.quotes" :key="i">{{ i === 0 ? 'A' : 'B' }} · {{ quote }}</blockquote>
      </details>
    </t-dialog>
    <component :is="grouped ? 'details' : 'div'" v-for="group in sections" :key="group.id">
      <summary v-if="grouped">{{ group.topic }} ({{ group.cases.length }})</summary>
      <t-button v-if="grouped && editable && suggested(group).length" :disabled="busy" @click="act(() => adoptSuggestions(kb, group.id, suggested(group)))">{{ t('conflict.adopt') }} ({{ suggested(group).length }})</t-button>
    <article v-for="item in group.cases" :key="item.id">
      <strong>{{ t('conflict.' + item.status) }}</strong>
      <p>{{ item.reason }}</p>
      <div class="sides">
        <div v-for="(side, index) in [item.a, item.b]" :key="index">
          <t-button variant="text" @click="source(side)">{{ index === 0 ? 'A' : 'B' }} · {{ side.title }}</t-button>
          <blockquote>{{ side.quote }}</blockquote>
          <small>{{ side.condition }} · {{ side.conclusion }}</small>
        </div>
      </div>
      <details v-if="item.details?.proof?.checks">
        <summary>{{ t('conflict.proof') }}</summary>
        <p v-if="item.details.proof.confidence">
          {{ t('conflict.modelConfidence', { score: n(item.details.proof.confidence.score, { style: 'percent', maximumFractionDigits: 1 }) }) }}
          · {{ item.details.proof.confidence.reason }}
        </p>
        <div v-for="(finding, key) in item.details.proof.checks" :key="key">
          <strong>{{ t('conflict.' + key) }}</strong> · {{ finding.reason }}
          <blockquote v-for="cite in finding.citations" :key="cite.evidence + cite.start">{{ cite.evidence.startsWith('a/') ? 'A' : 'B' }} · {{ cite.quote }} <small>({{ cite.start }}–{{ cite.end }})</small></blockquote>
        </div>
      </details>
      <p v-if="item.details?.proof?.suggestion">{{ t('conflict.suggestion') }} · {{ t('conflict.' + item.details.proof.suggestion.action) }} · {{ item.details.proof.suggestion.scope }} · {{ item.details.proof.suggestion.reason }}</p>
      <footer>
        <t-button v-if="editable && item.status === 'pending' && item.suggestion_id && item.group_id" size="small" :disabled="busy" @click="act(() => adoptSuggestions(kb, item.group_id, [item]))">{{ t('conflict.adopt') }}</t-button>
        <template v-if="editable && item.status !== 'stale'">
          <t-button v-for="action in (['keep_a', 'keep_b', 'no_conflict', 'undo'] as const)" :key="action" size="small" variant="outline"
            :disabled="busy || action === item.status || (action === 'undo' && item.status === 'pending')"
            @click="act(async () => { await decide(kb, item, action); historyId = '' })">{{ t('conflict.' + action) }}</t-button>
        </template>
        <t-button size="small" variant="text" @click="inspectSources(item.id)">{{ t('conflict.preview') }}</t-button>
        <t-button size="small" variant="text" @click="showHistory(item)">{{ t('conflict.history') }}</t-button>
      </footer>
      <p v-if="preview?.id === item.id">A · {{ t('conflict.' + preview.a) }} / B · {{ t('conflict.' + preview.b) }}</p>
      <template v-if="historyId === item.id">
        <p v-if="!historyRows?.length">{{ t('conflict.noHistory') }}</p>
        <p v-for="row in historyRows" :key="row.revision">{{ new Date(row.created_at).toLocaleString() }} · {{ row.actor }} · {{ t('conflict.' + row.action) }}</p>
      </template>
    </article>
    </component>
    <t-pagination v-if="total > 25" :total="total" :current="page" :page-size="25" :show-page-size="false" @current-change="(v: number) => { page = v; refresh() }" />
    <t-dialog :visible="!!faq" :header="faq?.standard_question" :footer="false" @close="faq = undefined">
      <p v-for="answer in faq?.answers" :key="answer">{{ answer }}</p>
    </t-dialog>
  </section>
</template>

<style scoped>
.conflict-list { padding: 20px; overflow: auto; flex: 1; }
header, footer { display: flex; flex-wrap: wrap; gap: 12px; align-items: center; }
article { padding: 18px 0; border-bottom: 1px solid var(--td-component-stroke); }
.sides { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(260px, 100%), 1fr)); gap: 16px; margin: 12px 0; }
blockquote { white-space: pre-wrap; overflow-wrap: anywhere; margin: 8px 0; padding-left: 12px; border-left: 2px solid var(--td-component-stroke); }
</style>
