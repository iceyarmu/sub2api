import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import GroupSelector from '../GroupSelector.vue'

const authState = { isSimpleMode: false }

vi.mock('@/stores', () => ({ useAuthStore: () => authState }))
vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return { ...actual, useI18n: () => ({ t: (key: string) => key }) }
})

const groups = [
  { id: 1, name: 'Basic', platform: 'anthropic', status: 'active' },
  { id: 2, name: 'Composite', platform: 'composite', status: 'active' }
] as any

const mountSelector = (modelValue: number[] = []) => mount(GroupSelector, {
  props: { modelValue, groups },
  global: { stubs: { GroupBadge: { props: ['name'], template: '<span>{{ name }}</span>' }, Icon: true } }
})

describe('GroupSelector simple-mode binding policy', () => {
  beforeEach(() => { authState.isSimpleMode = false })

  it('hides composite groups in simple mode and preserves basic groups', () => {
    authState.isSimpleMode = true
    const wrapper = mountSelector()
    expect(wrapper.text()).toContain('Basic')
    expect(wrapper.text()).not.toContain('Composite')
  })

  it('keeps composite groups available in advanced mode', () => {
    const wrapper = mountSelector()
    expect(wrapper.text()).toContain('Composite')
  })

  it('cleans hidden historical composite IDs while preserving visible selections', () => {
    authState.isSimpleMode = true
    const wrapper = mountSelector([1, 2])
    expect(wrapper.emitted('update:modelValue')).toEqual([[[1]]])
  })
})

it('allows Grok accounts to select Claude and OpenAI groups without allowing the reverse', async () => {
  authState.isSimpleMode = false
  const wrapper = mountSelector()
  await wrapper.setProps({ platform: 'grok', groups: [...groups,
    { id: 3, name: 'OpenAI group', platform: 'openai' },
    { id: 4, name: 'Grok group', platform: 'grok' },
  ] })
  expect(wrapper.text()).toContain('OpenAI group')
  expect(wrapper.text()).toContain('Grok group')
  expect(wrapper.text()).toContain('Composite')
  expect(wrapper.text()).toContain('Basic')
  await wrapper.setProps({ platform: 'anthropic' })
  expect(wrapper.text()).not.toContain('Grok group')
  await wrapper.setProps({ platform: 'openai' })
  expect(wrapper.text()).not.toContain('Grok group')
  wrapper.unmount()
})
