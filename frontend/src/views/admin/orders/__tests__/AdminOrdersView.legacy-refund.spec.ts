import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import en from '@/i18n/locales/en/misc'
import zh from '@/i18n/locales/zh/misc'
import AdminOrdersView from '../AdminOrdersView.vue'

const { client, store, t } = vi.hoisted(() => ({
  client: { get: vi.fn(), post: vi.fn() },
  store: { showSuccess: vi.fn(), showError: vi.fn() },
  t: vi.fn()
}))
vi.mock('@/api/client', () => ({ apiClient: client }))
vi.mock('@/stores/app', () => ({ useAppStore: () => store }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t }) }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<slot />' } }))
enableAutoUnmount(afterEach)

const id = '9223372036854775806'
const challenge = { success: false, warning_code: 'REFUND_LEGACY_REVIEW_REQUIRED', legacy_review_id: id }
const force = { success: false, require_force: true, warning: 'insufficient balance' }
const original = { amount: 20, reason: 'return', deduct_balance: true, force: false }
const endpoint = '/admin/payment/orders/1/refund'
const checkbox = '#legacy-refund-reviewed'
const orders = [1, 2].map(id => ({
  id, status: 'REFUND_FAILED', amount: 20, pay_amount: 20, refund_request_reason: original.reason,
  created_at: '2026-09-01', expires_at: '2026-09-02'
}))

function reply(data: object, status = 200) {
  client.post.mockResolvedValueOnce({ status, data })
}

function pending<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>(done => { resolve = done })
  return { promise, resolve }
}

// Exercise the real approval form and admin API with a simulated HTTP transport.
async function open() {
  const view = mount(AdminOrdersView, {
    attachTo: document.body,
    global: { stubs: {
      OrderTable: {
        inheritAttrs: false, props: ['orders'],
        template: '<div v-for="row in orders" :key="row.id" :id="\'row-\' + row.id"><slot name="actions" :row="row" /></div>'
      },
      Teleport: true, Select: true, Pagination: true, Icon: true, OrderStatusBadge: true
    } }
  })
  await flushPromises()
  const retry = (order = 1) => view.get('#row-' + order + ' button:last-child')
  const submit = () => view.get('button[form="refund-form"]')
  const click = async () => {
    await submit().trigger('click')
    await flushPromises()
  }
  const cancel = () => view.get('.modal-footer button[type="button"]').trigger('click')
  const checked = (selector = checkbox) => (view.get(selector).element as HTMLInputElement).checked
  await retry().trigger('click')
  return { view, retry, submit, click, cancel, checked }
}

describe('manual review of ambiguous historical refunds', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    t.mockImplementation((key: string) => key)
    client.get.mockResolvedValue({ data: { items: orders, total: 2 } })
  })

  it.each([['zh', zh], ['en', en]] as const)('requires independent consent and a second click in %s', async (_, locale) => {
    const { legacyRefundWarning, legacyRefundChecked } = locale.payment.admin
    t.mockImplementation((key: string, args?: { id: string }) => {
      if (key === 'payment.admin.legacyRefundWarning') return legacyRefundWarning.replace('{id}', args!.id)
      if (key === 'payment.admin.legacyRefundChecked') return legacyRefundChecked
      return key
    })
    reply({ ...challenge, warning: 'pending manual review' })
    reply({ success: true })
    const { view, submit, click, checked } = await open()
    await click()
    expect(client.post).toHaveBeenCalledWith(endpoint, original)
    expect(view.text()).toContain(legacyRefundWarning.replace('{id}', id))
    expect(view.text()).toContain(legacyRefundChecked)
    expect(checked()).toBe(false)
    expect(view.find('#force-refund').exists()).toBe(false)
    expect(submit().attributes('disabled')).toBeDefined()
    await view.get('#refund-form').trigger('submit')
    await view.get(checkbox).setValue(true)
    expect(client.post).toHaveBeenCalledTimes(1)
    expect(store.showSuccess).not.toHaveBeenCalled()
    expect(submit().attributes('disabled')).toBeUndefined()
    await click()
    expect(client.post).toHaveBeenCalledTimes(2)
    expect(client.post).toHaveBeenLastCalledWith(endpoint, { ...original, reviewed_failure_id: id })
    expect(store.showSuccess).toHaveBeenCalledWith('payment.admin.refundSuccess')
    expect(view.find('#refund-form').exists()).toBe(false)
  })

  it.each([true, false])('keeps separate confirmations when force comes first = %s', async forceFirst => {
    reply(forceFirst ? force : challenge)
    reply(forceFirst ? challenge : force)
    reply({ success: false, warning: 'gateway refund is pending confirmation' })
    const { view, click, checked } = await open()
    await click()
    const first = forceFirst ? '#force-refund' : checkbox
    const second = forceFirst ? checkbox : '#force-refund'
    await view.get(first).setValue(true)
    await click()
    expect(client.post).toHaveBeenLastCalledWith(endpoint, {
      ...original, ...(forceFirst ? { force: true } : { reviewed_failure_id: id })
    })
    expect(checked(first)).toBe(true)
    expect(checked(second)).toBe(false)
    await view.get('#refund-form').trigger('submit')
    await view.get(second).setValue(true)
    expect(client.post).toHaveBeenCalledTimes(2)
    await click()
    expect(client.post).toHaveBeenLastCalledWith(endpoint, { ...original, reviewed_failure_id: id, force: true })
    expect(store.showSuccess).toHaveBeenCalledWith('payment.admin.refundPending')
  })

  it.each([
    ['input[type="number"]', '10', '20'],
    ['textarea', 'changed', original.reason],
    ['#deduct-balance', false, true]
  ] as const)('discards consent even after reverting %s', async (selector, changed, initial) => {
    reply(challenge)
    reply(challenge)
    const { view, click, checked } = await open()
    await click()
    await view.get(checkbox).setValue(true)
    await view.get(selector).setValue(changed)
    await view.get(selector).setValue(initial)
    expect(view.find(checkbox).exists()).toBe(false)
    await click()
    expect(client.post).toHaveBeenLastCalledWith(endpoint, original)
    expect(checked()).toBe(false)
  })

  it.each([1, 2])('forgets a confirmed review before opening order %s', async order => {
    reply(challenge)
    reply(challenge)
    const { view, click, cancel, retry, checked } = await open()
    await click()
    await view.get(checkbox).setValue(true)
    await cancel()
    await retry(order).trigger('click')
    expect(view.find(checkbox).exists()).toBe(false)
    await click()
    expect(client.post).toHaveBeenLastCalledWith('/admin/payment/orders/' + order + '/refund', original)
    expect(checked()).toBe(false)
  })

  it('requires explicit review on a fresh challenge even for the same audit ID', async () => {
    reply(challenge)
    reply(challenge)
    reply({ ...challenge, legacy_review_id: '9' })
    client.post.mockRejectedValueOnce(new Error('timeout'))
    const { view, click, checked } = await open()
    await click()
    for (const expected of [id, id, '9']) {
      expect(checked()).toBe(false)
      await view.get(checkbox).setValue(true)
      await click()
      expect(client.post).toHaveBeenLastCalledWith(endpoint, { ...original, reviewed_failure_id: expected })
    }
    expect(store.showError).toHaveBeenCalledTimes(1)
    expect(view.find('#refund-form').exists()).toBe(false)
    expect(client.post).toHaveBeenCalledTimes(4)
  })

  it('ignores late details, duplicate submits and late responses from a closed approval', async () => {
    const details = pending<object>()
    const oldRequest = pending<object>()
    const currentRequest = pending<object>()
    client.post.mockReturnValueOnce(oldRequest.promise).mockReturnValueOnce(currentRequest.promise)
    const { view, cancel, retry, submit } = await open()
    await cancel()
    client.get.mockReturnValueOnce(details.promise)
    await view.get('#row-2 button').trigger('click')
    await view.get('[aria-label="Close modal"]').trigger('click')
    await retry().trigger('click')
    details.resolve({ data: { order: orders[1] } })
    await flushPromises()
    const form = view.get('#refund-form')
    await Promise.all([form.trigger('submit'), form.trigger('submit')])
    expect(client.post).toHaveBeenCalledTimes(1)
    expect(client.post).toHaveBeenCalledWith(endpoint, original)
    expect(view.get('textarea').attributes('disabled')).toBeDefined()
    await cancel()
    expect(retry().attributes('disabled')).toBeDefined()
    await retry(2).trigger('click')
    await submit().trigger('click')
    oldRequest.resolve({ status: 200, data: challenge })
    await flushPromises()
    expect(submit().attributes('disabled')).toBeDefined()
    expect(view.find(checkbox).exists()).toBe(false)
    expect(client.post).toHaveBeenLastCalledWith('/admin/payment/orders/2/refund', original)
    currentRequest.resolve({ status: 200, data: challenge })
    await flushPromises()
    expect(view.find(checkbox).exists()).toBe(true)
    expect(client.post).toHaveBeenCalledTimes(2)
  })

  it('keeps a reviewed refund locked until the list refreshes even when the dialog is closed', async () => {
    reply(challenge)
    const reviewed = pending<object>()
    const refreshed = pending<object>()
    client.post.mockReturnValueOnce(reviewed.promise)
    const { view, retry, click, cancel } = await open()
    await click()
    await view.get(checkbox).setValue(true)
    const form = view.get('#refund-form')
    await Promise.all([form.trigger('submit'), form.trigger('submit')])
    await cancel()
    expect(client.post).toHaveBeenCalledTimes(2)
    expect(client.post).toHaveBeenLastCalledWith(endpoint, { ...original, reviewed_failure_id: id })
    client.get.mockReturnValueOnce(refreshed.promise)
    reviewed.resolve({ status: 200, data: { success: true } })
    await flushPromises()
    expect(retry().attributes('disabled')).toBeDefined()
    refreshed.resolve({ data: { items: [orders[1]], total: 1 } })
    await flushPromises()
    expect(view.find('#row-1').exists()).toBe(false)
    expect(store.showSuccess).not.toHaveBeenCalled()
  })

  it('does not turn a text-only warning or a force response into review consent', async () => {
    reply({ success: false, warning: 'REFUND_LEGACY_REVIEW_REQUIRED' })
    reply(force)
    reply({ success: true })
    const { view, click } = await open()
    await click()
    expect(view.find(checkbox).exists()).toBe(false)
    await click()
    await view.get('#force-refund').setValue(true)
    await click()
    expect(client.post.mock.calls).toEqual([
      [endpoint, original], [endpoint, original], [endpoint, { ...original, force: true }]
    ])
  })

  it.each([
    { success: false, warning_code: 'REFUND_REVIEW_REQUIRED', warning: 'pending review' },
    { ...force, warning_code: 'OTHER' },
    { ...challenge, legacy_review_id: 123 },
    { success: false, warning: 'unknown' }
  ])('drops an existing confirmation on an incompatible response %j', async response => {
    reply(challenge)
    reply(response)
    const { view, click } = await open()
    await click()
    await view.get(checkbox).setValue(true)
    await click()
    expect(view.find('#refund-form').exists()).toBe(false)
    expect(client.post).toHaveBeenCalledTimes(2)
    expect(store.showSuccess).not.toHaveBeenCalled()
    expect(store.showError).toHaveBeenCalledTimes(1)
  })

  it.each([
    ...[undefined, null, false, 9, 9007199254740992, ['1'], {}, '', '0', '01', '-1', '+1', '1.0', '1e1', '1\n', ' 1']
      .map(legacy_review_id => ({ legacy_review_id })),
    { warning_code: undefined }, { warning_code: 'REFUND_REVIEW_REQUIRED' }, { warning_code: 'OTHER' },
    { success: true }, { success: undefined }, { success: 'false' }, { warning: {} },
    { require_force: true }, { require_force: 'false' }
  ])('fails closed for malformed or contradictory review fields %j', async fields => {
    reply({ ...challenge, ...fields })
    const { view, click } = await open()
    await click()
    expect(client.post).toHaveBeenCalledTimes(1)
    expect(view.find('#refund-form').exists()).toBe(false)
    expect(store.showError).toHaveBeenCalledWith('payment.errors.REFUND_REVIEW_REQUIRED')
    expect(store.showSuccess).not.toHaveBeenCalled()
  })

  it('never treats another HTTP status as authorization to carry a review ID', async () => {
    reply(challenge, 202)
    const { view, click } = await open()
    await click()
    expect(view.find(checkbox).exists()).toBe(false)
    expect(store.showError).toHaveBeenCalledWith('payment.errors.REFUND_REVIEW_REQUIRED')
  })
})
