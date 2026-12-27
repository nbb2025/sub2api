import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import RechargeTeams from '../RechargeTeams.vue'

const api = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh-CN' } }) }))
enableAutoUnmount(afterEach)
beforeEach(() => { vi.clearAllMocks(); vi.spyOn(window, 'confirm').mockReturnValue(true) })
afterEach(() => vi.restoreAllMocks())
const endpoint = '/admin/payment/campaigns/3/teams'
async function panel(state = 'open', reserved = 0) {
  const campaign = { id: 3, enabled: true, plaza_enabled: true, rules: { size: 3, currency: 'CNY', end: '2099-03-03T12:00:00Z' } }
  const row = { id: 'team-3', state, paid: 1, reserved, revision: 7, note: '', listing: 'private',
    price: { pay: 18000, credit: 18000, extra: 2000 }, credited: 2000, pending: 0, members: [
      { order_id: 4073, user_id: 10, status: 'COMPLETED', credited: 2000, makeup: 2000 }
    ], expires: '2099-03-02T00:00:00Z', sprint_until: '2099-03-01T00:00:00Z' }
  api.get.mockResolvedValue({ data: { total: 1, items: [row] } })
  const wrapper = mount(RechargeTeams, { props: { campaign } })
  await flushPromises()
  const button = (name: string) => wrapper.findAll('button').find(b => b.text().includes(name))!
  await button('详情 / 编辑').trigger('click')
  return { wrapper, button }
}
describe('group management', () => {
  it('extends a single window from its existing deadline and submits its revision', async () => {
    const { wrapper, button } = await panel()
    expect(wrapper.text()).toContain('PAY-4073')
    expect(wrapper.text()).toContain('人工补发 +$20.00')
    await button('+180').trigger('click')
    await wrapper.get('form.space-y-3 select').setValue('public')
    await wrapper.get('form.space-y-3').trigger('submit')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith(endpoint + '/team-3', {
      revision: 7, listing: 'public', reason: '', sprint_until: '2099-03-01T03:00:00.000Z'
    })
  })
  it('only allows notes for ended groups and searches by order', async () => {
    const { wrapper, button } = await panel('won')
    expect(button('提前结束')).toBeUndefined()
    expect(wrapper.find('input[type=datetime-local]').exists()).toBe(false)
    await wrapper.get('input[type=search]').setValue('4073')
    await wrapper.get('select').setValue('ended')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith(endpoint, { params: { state: 'ended', q: '4073', page: 1 } })
    expect(api.put).not.toHaveBeenCalled()
  })
  it('prevents closure with unpaid seats', async () => {
    const { button } = await panel('open', 1)
    expect(button('提前结束').attributes()).toHaveProperty('disabled')
  })
})
