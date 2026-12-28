import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import messages from '@/i18n/locales/zh/admin/accounts'
import type { Account } from '@/types'
import CopyOAuthAccountModal from '../CopyOAuthAccountModal.vue'

const { copyOAuth, showSuccess } = vi.hoisted(() => ({ copyOAuth: vi.fn(), showSuccess: vi.fn() }))
vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { copyOAuth } } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showSuccess }) }))

const mountDialog = () => mount(CopyOAuthAccountModal, {
  props: {
    account: {
      id: 42, platform: 'openai', type: 'oauth', name: 'source', schedulable: true, priority: 7,
      concurrency: 3, rate_multiplier: 0, proxy_id: 5, proxy_fallback_origin_id: 6,
      proxy_fallback_origin_name: 'original proxy', group_ids: [17, 18]
    } as Account,
    groups: [{ id: 17, name: 'team' }]
  },
  global: {
    plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { admin: messages, common: { close: '关闭' } } } })],
    stubs: { teleport: true }
  }
})

describe('CopyOAuthAccountModal', () => {
  beforeEach(() => {
    copyOAuth.mockReset().mockResolvedValue({ id: 55, name: 'new' })
    showSuccess.mockReset()
  })

  it('ignores blank and duplicate lines and retries only failed RTs without revealing raw errors', async () => {
    copyOAuth.mockResolvedValueOnce({ id: 1 }).mockRejectedValueOnce({
      reason: 'OAUTH_COPY_EXCHANGE_FAILED', message: 'upstream leaked private-rt'
    })
    const wrapper = mountDialog()
    const input = wrapper.get('textarea')
    expect(wrapper.text()).toContain('倍率 0×')
    expect(wrapper.text()).toContain('team / #18')
    expect(wrapper.text()).toContain('original proxy')
    expect(wrapper.get('button.btn-primary').attributes('disabled')).toBeDefined()
    await input.setValue('  first \n\nprivate-rt\n first\n third  ')
    expect(input.classes()).toContain('masked')
    expect(wrapper.text()).toContain('已忽略 1 个重复 RT')
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(copyOAuth.mock.calls).toEqual([[42, 'first'], [42, 'private-rt'], [42, 'third']])
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(wrapper.text()).toContain('成功 2 个，失败 1 个')
    expect(wrapper.text()).toContain('第 3 行')
    expect(wrapper.text()).not.toContain('private-rt')
    expect(wrapper.get('textarea').element.value).toBe('private-rt')
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(copyOAuth.mock.calls.slice(3)).toEqual([[42, 'private-rt']])
    expect(wrapper.get('textarea').element.value).toBe('')
    expect(wrapper.emitted('created')).toHaveLength(2)
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(showSuccess).toHaveBeenCalledOnce()
    wrapper.unmount()
  })

  it('stops between accounts, prevents double submit and keeps unprocessed rows', async () => {
    let finish!: () => void
    copyOAuth.mockImplementationOnce(() => new Promise<void>(resolve => { finish = resolve }))
    const wrapper = mountDialog()
    await wrapper.get('textarea').setValue('first\nsecond\nthird')
    const submit = wrapper.get('button.btn-primary')
    await Promise.all([submit.trigger('click'), submit.trigger('click')])
    expect(copyOAuth).toHaveBeenCalledTimes(1)
    expect(wrapper.get('textarea').attributes('disabled')).toBeDefined()
    await wrapper.get('button.btn-secondary').trigger('click')
    finish()
    await flushPromises()
    expect(copyOAuth).toHaveBeenCalledTimes(1)
    expect(wrapper.get('textarea').element.value).toBe('second\nthird')
    expect(wrapper.text()).toContain('未处理 2 个')
    expect(wrapper.emitted('created')).toHaveLength(1)
    wrapper.unmount()
  })

  it('does not announce creation on total failure and discards input on remount', async () => {
    copyOAuth.mockRejectedValue({ reason: 'OAUTH_COPY_RT_IN_USE' })
    const wrapper = mountDialog()
    await wrapper.get('textarea').setValue('already-used')
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('RT 已绑定其他账号')
    expect(wrapper.emitted('created')).toBeUndefined()
    expect(wrapper.emitted('close')).toBeUndefined()
    wrapper.unmount()
    const next = mountDialog()
    expect(next.get('textarea').element.value).toBe('')
    next.unmount()
  })
})
