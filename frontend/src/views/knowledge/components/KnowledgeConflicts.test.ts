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
