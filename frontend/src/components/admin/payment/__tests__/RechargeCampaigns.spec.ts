import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import RechargeCampaigns from '../RechargeCampaigns.vue'

const api = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn(), put: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: api }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ locale: { value: 'zh-CN' } }) }))
enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.clearAllMocks()
  api.get.mockResolvedValue({ data: [] })
})
afterEach(() => vi.restoreAllMocks())

const endpoint = '/admin/payment/campaigns'
describe('recharge campaigns', () => {
  it('allows global team lookup without knowing the activity', async () => {
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    api.get.mockResolvedValue({data:{items:[],total:0}})
    await wrapper.findAll('button').find(b=>b.text()==='全部拼团')!.trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith('/admin/payment/teams',{params:{page:1,state:'',q:''}})
    expect(wrapper.text()).toContain('没有符合条件的拼团')
  })
  it.each([
    ['discount', { off: 10, gift: 0, size: 3, prizes: [] }],
    ['fixed', { off: 0, gift: 300, size: 3, prizes: [] }],
    ['draw', { off: 0, gift: 0, size: 0, prizes: [{ cents: 0, count: 90 }, { cents: 100, count: 10 }] }]
  ] as const)('submits only %s fields in cents and does not enable the draft', async (kind, terms) => {
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    await wrapper.get('header .btn-primary').trigger('click')
    await wrapper.get('form input').setValue('  春节活动 ')
    await wrapper.get('form select').setValue(kind)
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith(endpoint, expect.objectContaining({
      title: '春节活动', sprint_minutes: 0, face: 10000, currency: 'CNY', kind, ...terms
    }))
    expect(api.put).not.toHaveBeenCalled()
    expect(api.get).toHaveBeenCalledTimes(2)
  })

  it('doubles the displayed fixed reward budget only when opted in', async () => {
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    await wrapper.get('header .btn-primary').trigger('click')
    await wrapper.get('form input').setValue('周末闪拼')
    await wrapper.get('form select').setValue('fixed')
    expect(wrapper.text()).toContain('$90.00')
    await wrapper.get('input[type=checkbox]').setValue(true)
    expect(wrapper.text()).toContain('$180.00')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith(endpoint, expect.objectContaining({ gift: 300, sprint_minutes: 15 }))
  })

  it('keeps cards, relay, shared, host, reports and permanent referrals independent', async () => {
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    await wrapper.get('header .btn-primary').trigger('click')
    await wrapper.get('form input').setValue('三人团')
    await wrapper.get('form select').setValue('fixed')
    for (const key of ['card','relay','leader','report']) await wrapper.get('input[name='+key+']').setValue(true)
    expect(wrapper.text()).toContain('$330.00')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.post).toHaveBeenCalledWith(endpoint,expect.objectContaining({
      card_rate:10, relay:true, shared:false, leader:true, report:true, permanent_aff:true, sprint_minutes:0
    }))
  })

  it('asks for confirmation before changing availability', async () => {
    api.get.mockResolvedValue({ data: [{
      id: 27, rules: { kind: 'draw', title: '周末', currency: 'CNY', face: 5000 },
      enabled: true, pending: 2, paid: 5, credited: 250, draws: 5
    }] })
    const confirm = vi.spyOn(window, 'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    expect(wrapper.text()).toContain('$2.50')
    await wrapper.get('article button').trigger('click')
    expect(api.put).not.toHaveBeenCalled()
    await wrapper.get('article button').trigger('click')
    await flushPromises()
    expect(confirm).toHaveBeenCalledTimes(2)
    expect(api.put).toHaveBeenCalledWith(endpoint + '/27/enabled', { enabled: false })
  })
})
