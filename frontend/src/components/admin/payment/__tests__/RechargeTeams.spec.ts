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
async function panel(state = 'open', reserved = 0, all = false, conflict = false) {
  const campaign = { id: 3, enabled: true, plaza_enabled: true, rules: { title:'双旦 QA', size: 3, currency: 'CNY', end: '2099-03-03T12:00:00Z' } }
  const row = { campaign, id: 'team-3', state, paid: 1, reserved, revision: 7, note: '', listing: 'private',
    price: { pay: 18000, credit: 18000, extra: 2000 }, credited: 2000, pending: 0, members: [
      { order_id: 4073, user_id: 10, status: 'COMPLETED', credited: 2000, ...(conflict ? { makeup_conflict: true } : { makeup: 2000 }) }
    ], expires: '2099-03-02T00:00:00Z', sprint_until: '2099-03-01T00:00:00Z' }
  api.get.mockResolvedValue({ data: { total: 1, items: [row] } })
  const wrapper = mount(RechargeTeams, { props: all ? {} : { campaign } })
  await flushPromises()
  const button = (name: string) => wrapper.findAll('button').find(b => b.text().includes(name))!
  await button('详情 / 编辑').trigger('click')
  return { wrapper, button }
}
describe('group management', () => {
  it('flags conflicting credits for review without projecting another payment', async () => {
    const { wrapper } = await panel('won', 0, true, true)
    expect(wrapper.text()).toContain('补发归属待核对')
    expect(wrapper.text()).toContain('未计入合计')
    expect(wrapper.text()).not.toContain('实际赠金合计')
    expect(wrapper.text()).not.toContain('人工补发 +')
    expect(api.put).not.toHaveBeenCalled()
  })
  it('extends a single window from its existing deadline and submits its revision', async () => {
    const { wrapper, button } = await panel()
    expect(wrapper.text()).toContain('PAY-4073')
    expect(wrapper.text()).toContain('人工补发 +$20.00')
    expect(wrapper.text()).toContain('实际赠金合计 $40.00')
    expect(wrapper.text()).toContain('合计到账 $40.00')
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
  it('filters across campaigns and edits only the campaign attached to that row',async () => {
    const {wrapper,button}=await panel('open',0,true)
    expect(wrapper.text()).toContain('双旦 QA')
    expect(api.get).toHaveBeenCalledWith('/admin/payment/teams',{params:{page:1,state:'',q:''}})
    await wrapper.get('[aria-label="Visibility"]').setValue('hidden')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/admin/payment/teams',{params:{page:1,state:'',q:'',listing:'hidden'}})
    await button('详情 / 编辑').trigger('click')
    await button('+60').trigger('click')
    await wrapper.get('form.space-y-3').trigger('submit')
    await flushPromises()
    expect(api.put).toHaveBeenCalledWith(endpoint + '/team-3',expect.objectContaining({sprint_until:'2099-03-01T01:00:00.000Z'}))
    expect(wrapper.emitted('changed')).toHaveLength(1)
  })
  it('protects timely payments while the last credit or a refund is being processed',async () => {
    const {wrapper,button}=await panel('settling',1,true)
    expect(wrapper.text()).toContain('已收到付款')
    expect(button('提前结束')).toBeUndefined()
    expect(wrapper.find('input[type=datetime-local]').exists()).toBe(false)
    expect(wrapper.find('form.space-y-3 select').exists()).toBe(false)
  })
  it('shows when a deadline shortcut is capped and refuses invalid sprint dates', async () => {
    const {wrapper,button}=await panel()
    const dates=wrapper.findAll('input[type=datetime-local]')
    await dates[1]!.setValue((dates[0]!.element as HTMLInputElement).value)
    await button('+180').trigger('click')
    expect(wrapper.text()).toContain('已到可延长的最晚时间')
    await dates[1]!.setValue('2100-01-01T00:00:00')
    await wrapper.get('form.space-y-3').trigger('submit')
    expect(wrapper.text()).toContain('不能超过成团截止')
    expect(api.put).not.toHaveBeenCalled()
  })
  it('prevents closure with unpaid seats', async () => {
    const { button } = await panel('open', 1)
    expect(button('提前结束').attributes()).toHaveProperty('disabled')
  })
})
