import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../../test-utils/vueFixture'

test('a late response from an older scan refresh cannot replace the latest decisions', async t => {
  const f = fixture(t)
  let release!: (value: unknown) => void
  let calls = 0
  const response = (id: string) => ({ data: { cases: [{ id }], scans: [], scope: { enabled: false, active: '' }, total: 1 } })
  const { vm } = f.component(new URL('./KnowledgeConflicts.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { error() {} } },
    '@/utils/request': {},
    '@/api/knowledge-base/conflicts': {
      conflicts: async () => ++calls === 1 ? new Promise(resolve => { release = resolve }) : response('new'),
    },
  }, { kb: 'kb', editable: true })
  await flush()
  await vm.refresh()
  release(response('old'))
  await flush()
  assert.equal(vm.data.cases[0].id, 'new')
})

test('group browsing uses its own pagination and exposes pending recommendations', async t => {
  const f = fixture(t)
  const pages: number[] = []
  const group = {
    id: 'g', topic: '退款期限',
    cases: [{ id: 'a', status: 'pending', suggestion_id: 's' }, { id: 'b', status: 'keep_b', suggestion_id: 't' }],
  }
  const { vm } = f.component(new URL('./KnowledgeConflicts.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { error() {} } },
    '@/utils/request': {},
    '@/api/knowledge-base/conflicts': {
      conflicts: async () => ({ data: { cases: [], scans: [], scope: { enabled: false, active: '' }, total: 2 } }),
      conflictGroups: async (_kb: string, page: number) => {
        pages.push(page)
        return { data: { groups: [group], total: 1, topics: [] } }
      },
    },
  }, { kb: 'kb', editable: true })
  await flush()
  vm.toggleGroups()
  await flush()
  assert.deepEqual(pages, [1])
  assert.equal(vm.sections[0].id, group.id)
  assert.deepEqual(vm.suggested(group).map((c: { id: string }) => c.id), ['a'])
})
