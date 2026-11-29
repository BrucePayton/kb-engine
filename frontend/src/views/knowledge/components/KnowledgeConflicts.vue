<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { conflicts, decide, enableScans, history, startScan, type ConflictCase, type ConflictSide } from '@/api/knowledge-base/conflicts'
import { get } from '@/utils/request'

const props = defineProps<{ kb: string; editable: boolean }>()
const emit = defineEmits<{ source: [id: string]; wiki: [slug: string] }>()
const { t } = useI18n()
const data = ref<Awaited<ReturnType<typeof conflicts>>['data']>()
const historyRows = ref<Awaited<ReturnType<typeof history>>['data']>()
const faq = ref<{ standard_question: string; answers: string[] }>()
const historyId = ref('')
const busy = ref(false)
const page = ref(1)
const latest = computed(() => data.value?.scans?.[0])
const errorMessage = ref('')
let generation = 0
let timer: ReturnType<typeof setTimeout>
let mounted = true
async function refresh() {
  clearTimeout(timer)
  const request = ++generation
  try {
    const result = await conflicts(props.kb, page.value)
    if (mounted && request === generation) { data.value = result.data; errorMessage.value = '' }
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
      <t-button variant="text" :disabled="busy" @click="refresh">{{ t('conflict.refresh') }}</t-button>
    </header>
    <t-alert v-if="errorMessage" theme="error" :message="errorMessage" />
    <p v-if="latest">{{ t('conflict.last') }} · {{ t('conflict.' + latest.status) }} · {{ latest.processed }} / {{ latest.total }} <span v-if="latest.error">{{ latest.error }}</span></p>
    <p v-if="data && !data.total">{{ t('conflict.empty') }}</p>
    <article v-for="item in data?.cases" :key="item.id">
      <strong>{{ t('conflict.' + item.status) }}</strong>
      <p>{{ item.reason }}</p>
      <div class="sides">
        <div v-for="(side, index) in [item.a, item.b]" :key="index">
          <t-button variant="text" @click="source(side)">{{ index === 0 ? 'A' : 'B' }} · {{ side.title }}</t-button>
          <blockquote>{{ side.quote }}</blockquote>
          <small>{{ side.condition }} · {{ side.conclusion }}</small>
        </div>
      </div>
      <footer>
        <template v-if="editable && item.status !== 'stale'">
          <t-button v-for="action in (['keep_a', 'keep_b', 'no_conflict', 'undo'] as const)" :key="action" size="small" variant="outline"
            :disabled="busy || action === item.status || (action === 'undo' && item.status === 'pending')"
            @click="act(async () => { await decide(kb, item, action); historyId = '' })">{{ t('conflict.' + action) }}</t-button>
        </template>
        <t-button size="small" variant="text" @click="showHistory(item)">{{ t('conflict.history') }}</t-button>
      </footer>
      <template v-if="historyId === item.id">
        <p v-if="!historyRows?.length">{{ t('conflict.noHistory') }}</p>
        <p v-for="row in historyRows" :key="row.revision">{{ new Date(row.created_at).toLocaleString() }} · {{ row.actor }} · {{ t('conflict.' + row.action) }}</p>
      </template>
    </article>
    <t-pagination v-if="data && data.total > 25" :total="data.total" :current="page" :page-size="25" :show-page-size="false" @current-change="(v: number) => { page = v; refresh() }" />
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
