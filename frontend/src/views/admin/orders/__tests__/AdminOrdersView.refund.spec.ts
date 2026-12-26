import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import en from '@/i18n/locales/en/misc'
import zh from '@/i18n/locales/zh/misc'
import AdminOrdersView from '../AdminOrdersView.vue'

const { api, store, t } = vi.hoisted(() => ({
  api: { getOrders: vi.fn(), refundOrder: vi.fn(), queryRefund: vi.fn() },
  store: { showSuccess: vi.fn(), showError: vi.fn() },
  t: vi.fn()
}))
vi.mock('@/api/admin/payment', () => ({ adminPaymentAPI: api }))
vi.mock('@/stores/app', () => ({ useAppStore: () => store }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<slot />' } }))
enableAutoUnmount(afterEach)

async function submit(query = false) {
  const status = query ? 'REFUND_PENDING' : 'REFUND_FAILED'
  api.getOrders.mockResolvedValue({ data: { items: [{ id: 1, status }], total: 1 } })
  const wrapper = mount(AdminOrdersView, {
    global: { stubs: {
      OrderTable: { inheritAttrs: false, props: ['orders'], template: '<slot v-if="orders.length" name="actions" :row="orders[0]" />' },
      AdminRefundDialog: { props: ['show'], template: '<button v-if="show" id="submit" @click="$emit(\'confirm\', {amount:20, deduct_balance:true})" />' },
      BaseDialog: true, Select: true, Pagination: true, Icon: true
    } }
  })
  await flushPromises()
  const action = query ? 'payment.admin.queryRefundStatus' : 'payment.admin.retryRefund'
  const button = wrapper.findAll('button').find(item => item.text() === action)
  if (!button) throw new Error('Missing action ' + action)
  await button.trigger('click')
  if (!query) await wrapper.get('#submit').trigger('click')
  await flushPromises()
  expect(api.refundOrder).toHaveBeenCalledTimes(query ? 0 : 1)
  expect(api.queryRefund).toHaveBeenCalledTimes(query ? 1 : 0)
}

describe('admin refund review', () => {
  const code = 'REFUND_REVIEW_REQUIRED'
  beforeEach(() => {
    vi.resetAllMocks()
    t.mockImplementation((key: string) => key)
  })

  it.each([['zh', zh], ['en', en]] as const)('localizes %s review errors and warnings before checking legacy text', async (_, locale) => {
    const message = locale.payment.errors.REFUND_REVIEW_REQUIRED
    expect(message).toBeTruthy()
    t.mockImplementation((key: string) => key === 'payment.errors.' + code ? message : key)
    api.refundOrder.mockRejectedValueOnce({ code: 500, reason: code, message: 'fallback' })
    await submit()
    expect(store.showError).toHaveBeenLastCalledWith(message)
    for (const query of [false, true]) {
      vi.clearAllMocks()
      const endpoint = query ? api.queryRefund : api.refundOrder
      endpoint.mockResolvedValueOnce({ data: { success: false, warning_code: code, warning: 'pending review' } })
      await submit(query)
      expect(store.showError).toHaveBeenCalledWith(message)
      expect(store.showSuccess).not.toHaveBeenCalled()
    }
  })

  it('still recognizes the legacy pending response without a warning code', async () => {
    api.queryRefund.mockResolvedValueOnce({ data: { success: false, warning: 'gateway refund is pending confirmation' } })
    await submit(true)
    expect(store.showSuccess).toHaveBeenCalledWith('payment.admin.refundPending')
    expect(store.showError).not.toHaveBeenCalled()
  })
})
