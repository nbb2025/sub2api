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

describe('existing campaign and reward history', () => {
  const item = {
    id: 17, revision: 3, enabled: true, bound: true, paid: 2, pending: 1, credited: 200, draws: 3,
    rules: {kind:'draw',title:'充值抽奖',currency:'CNY',face:5000,limit:3,
      start:'2026-05-01T08:09:47.000Z', end:'2030-01-01T06:25:16.000Z',prizes:[{cents:100,count:5},{cents:0,count:6}]},
    remaining:[{cents:100,count:3},{cents:0,count:5}]
  }
  const fixture = async (overrides = {}) => {
    api.get.mockResolvedValue({ data: [{...item,...overrides}] })
    const wrapper = mount(RechargeCampaigns)
    await flushPromises()
    const press = async (label: string) => {
      await wrapper.findAll('button').find(b => b.text()===label)!.trigger('click')
      await flushPromises()
    }
    return { wrapper, press }
  }
  it('edits the original ID, preserves timestamp precision and protects already drawn prizes',async () => {
    const { wrapper,press } = await fixture()
    await press('编辑活动')
    const form = wrapper.get('#recharge-draft')
    expect(form.get('select').attributes('disabled')).toBeDefined()
    expect(form.get('input[type=datetime-local]').attributes('disabled')).toBeDefined()
    expect(form.text()).toContain('已抽 2 · 剩余 3')
    expect(form.get('fieldset input').attributes('disabled')).toBeDefined()
    await form.get('input').setValue('继续抽奖')
    const confirm = vi.spyOn(window,'confirm').mockReturnValueOnce(false).mockReturnValueOnce(true)
    await form.trigger('submit')
    await flushPromises()
    expect(api.put).not.toHaveBeenCalled()
    await form.trigger('submit')
    await flushPromises()
    expect(confirm).toHaveBeenCalledTimes(2)
    expect(api.post).not.toHaveBeenCalled()
    expect(api.put).toHaveBeenCalledWith(endpoint+'/17',{revision:3,rules:expect.objectContaining({...item.rules,title:'继续抽奖'})})
    expect(wrapper.find('#recharge-draft').exists()).toBe(false)
  })
  it('keeps newly added rows editable when zero and the first digit were previously drawn', async () => {
    const { wrapper, press } = await fixture()
    await press('编辑活动')
    await press('添加奖项')
    const form = wrapper.get('#recharge-draft')
    const amount = form.findAll('fieldset input')[4]
    const submit = form.get('button[type=submit]')
    expect(amount.attributes('disabled')).toBeUndefined()
    expect(submit.attributes('disabled')).toBeDefined()
    await amount.setValue('1')
    expect(amount.attributes('disabled')).toBeUndefined()
    expect(form.get('[role=alert]').text()).toContain('额度不能重复')
    await form.trigger('submit')
    expect(api.put).not.toHaveBeenCalled()
    await amount.setValue('10')
    expect(submit.attributes('disabled')).toBeUndefined()
    expect(form.text()).toContain('已抽 0 · 剩余 1')
    await press('移除')
    expect(form.findAll('fieldset input')).toHaveLength(6)
    await form.findAll('button').filter(b => b.text()==='移除')[2].trigger('click')
    expect(form.findAll('fieldset input')).toHaveLength(4)
    expect(form.text()).toContain('已抽 2 · 剩余 3')
  })
  it('locks unresolved inventory and retains edits on a stale revision conflict',async () => {
    const { wrapper,press } = await fixture({awaiting_draw:true,enabled:false})
    await press('编辑活动')
    const form = wrapper.get('#recharge-draft')
    expect(form.get('fieldset').attributes('disabled')).toBeDefined()
    await form.get('input').setValue('改名')
    api.put.mockRejectedValueOnce(new Error('活动已被修改，请刷新后再编辑'))
    await form.trigger('submit')
    await flushPromises()
    expect(wrapper.get('[role=alert]').text()).toContain('请刷新')
    expect(wrapper.get('form input').element.value).toBe('改名')
    await press('取消')
    await press('新建活动')
    expect(wrapper.get('form input').element.value).toBe('')
    expect(wrapper.find('form fieldset[disabled]').exists()).toBe(false)
  })
  it('loads and filters individual credits, losses and pending payouts without creating payments',async () => {
    const { wrapper,press } = await fixture()
    const row = {order_id:99, user_id:5,slot:1,email:'user@example.invalid',time:'2026-03-02T00:00:00Z',cents:100,credited:true,revealed:true}
    api.get.mockResolvedValueOnce({data:{items:[row,{...row,slot:2,credited:false}],next_cursor:'99:2'}})
    await press('赠送记录')
    expect(wrapper.text()).toContain('已到账')
    expect(wrapper.text()).toContain('到账中')
    api.get.mockResolvedValueOnce({data:{items:[{...row,slot:3,cents:0}]}})
    await press('加载更早记录')
    expect(api.get).toHaveBeenLastCalledWith(endpoint+'/17/rewards', expect.objectContaining({params:{q:'',cursor:'99:2'}}))
    expect(wrapper.text()).toContain('未中奖')
    api.get.mockResolvedValueOnce({data:{items:[]}})
    await wrapper.get('input[type=search]').setValue('#9')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith(endpoint+'/17/rewards',expect.objectContaining({params:{q:'#9',cursor:''}}))
    expect(wrapper.text()).toContain('没有匹配的赠送记录')
    expect(wrapper.text()).not.toContain(row.email)
    expect(api.post).not.toHaveBeenCalled()
    expect(api.put).not.toHaveBeenCalled()
  })
})
