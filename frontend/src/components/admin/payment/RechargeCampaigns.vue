<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import RechargeRewards from './RechargeRewards.vue'
import RechargeTeams from './RechargeTeams.vue'
import { apiClient } from '@/api/client'

interface Rules {
  title: string
  kind: 'discount' | 'fixed' | 'draw'
  currency: string
  face: number
  off: number
  gift: number
  size: number
  hours: number
  sprint_minutes?: number
  card_rate?: number
  relay?: boolean
  shared?: boolean
  leader?: boolean
  report?: boolean
  permanent_aff?: boolean
  capacity: number
  limit: number
  start: string
  end: string
  prizes?: { cents: number; count: number }[]
}
interface Campaign {
  revision?: number
  remaining?: Rules['prizes']
  bound?: boolean
  awaiting_draw?: boolean
  plaza_enabled?: boolean
  id: number
  rules: Rules
  enabled: boolean
  active?: number
  settling?: number
  listed?: number
  opened: number
  won: number
  sprint_wins: number
  cards: number
  paid: number
  pending: number
  draws: number
  credited: number
}
const { locale } = useI18n()
const l = (cn: string, en: string) => locale.value.startsWith('zh') ? cn : en
const kinds = computed(() => ({
  discount: l('拼团折扣','Group discount'),
  fixed: l('拼团固定赠金','Group credit'),
  draw: l('普通充值抽奖','Top-up draw')
}))
const localTime = (date: Date) => new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0,16)
const defaultDraft = () => ({
  kind: 'discount' as Rules['kind'], title: '', currency: 'CNY', face: 100, off: 10, gift: 3,
  card: false, cardRate: 10, relay: false, shared: false, leader: false, report: false, permanentAff: true,
  size: 3, hours: 24, sprint: false, sprintMinutes: 15, capacity: 10, limit: 1,
  start: localTime(new Date()), end: localTime(new Date(Date.now()+7*86400000)),
  prizes: [{ credit: 0, count: 90, used: 0 }, { credit: 1, count: 10, used: 0 }]
})
const draft = reactive(defaultDraft())
const editing = ref<Campaign>()
const groupLocked = computed(() => editing.value?.bound && editing.value.rules.kind !== 'draw')
const awards = ref<number>()
function toggleForm() {
  editing.value = undefined
  Object.assign(draft, defaultDraft())
  creating.value = !creating.value
}
// Keep consumption attached to the original row. Typing a new price, even
// one beginning with a used amount, must never lock the new input.
const duplicatePrize = computed(() => {
  if (draft.kind !== 'draw') return false
  const amounts = draft.prizes.map(p => cents(p.credit))
  return new Set(amounts).size !== amounts.length
})
function preservedDate(input: string, saved?: string) {
  return saved && localTime(new Date(saved)) === input ? saved : new Date(input).toISOString()
}
const creating = ref(false)
const expanded = ref<number>()
const allTeams = ref(false)
const managementKey = ref(0)
function showAllTeams() {
  expanded.value=undefined
  allTeams.value=!allTeams.value
}
function manage(id:number) { allTeams.value=false; expanded.value = expanded.value===id ? undefined : id }
function togglePlaza(item: Campaign) {
  const enabled=!item.plaza_enabled
  if(!window.confirm(enabled
    ? l('开启本活动广场？仅团长自愿公开或管理员单独上架的团可见。','Open this plaza? Only explicitly listed teams will appear.')
    : l('关闭广场后，广场停止接收新订单。原有私邀链接和在途订单不受影响。','Close the plaza? Invite links and existing orders are unaffected.'))) return
  void run(async()=>{await apiClient.put(base+'/'+item.id+'/plaza',{enabled})})
}
function copyCampaign(item:Campaign, edit=false) {
  editing.value = edit ? item : undefined
  awards.value = undefined
  error.value = ''
  const r=item.rules
  Object.assign(draft,{ kind:r.kind, title:r.title, currency:r.currency,face:r.face/100,
    off:r.off||10,gift:r.gift/100||3,card:!!r.card_rate,cardRate:r.card_rate||10,
    relay:!!r.relay,shared:!!r.shared,leader:!!r.leader,report:!!r.report,permanentAff:!!r.permanent_aff,
    size:r.size||3,hours:r.hours||24,sprint:!!r.sprint_minutes,sprintMinutes:r.sprint_minutes||15,
    capacity:r.capacity||10,limit:r.limit,start:localTime(edit ? new Date(r.start) : new Date()),end:localTime(edit ? new Date(r.end) : new Date(Date.now()+7*86400000)),
    prizes:r.prizes?.length ? r.prizes.map(p => {
      const left = item.remaining?.find(q => q.cents === p.cents)?.count ?? p.count
      return { credit: p.cents / 100, count: p.count, used: edit ? Math.max(0, p.count - left) : 0 }
    }) : [{credit:1,count:10,used:0}]})
  creating.value=true
  allTeams.value=false
  expanded.value=undefined
  window.requestAnimationFrame(()=>document.getElementById('recharge-draft')?.scrollIntoView?.({block:'start'}))
}
const busy = ref(false)
const error = ref('')
const campaigns = ref<Campaign[]>([])
const base = '/admin/payment/campaigns'
const cents = (v: number) => Math.round(v * 100)
const isDraw = computed(() => draft.kind === 'draw')
const money = (n: number) => '$' + (n / 100).toFixed(2)
const maxRate = computed(() => draft.relay || draft.shared ? 3 : draft.sprint ? 2 : 1)
const maxUnits = computed(() => (draft.size * maxRate.value + (draft.leader ? 2 : 0)) * draft.capacity)
const budget = computed(() => isDraw.value ? draft.prizes.reduce((sum,p) => sum + cents(p.credit)*p.count,0) : cents(draft.gift)*maxUnits.value)
function terms(r: Rules) {
  if (r.kind === 'draw') return r.prizes?.map(p => money(p.cents)+' × '+p.count).join(' · ')
  return [l(r.size+' 人团',r.size+' members'), r.hours+' h', r.kind==='discount' ? '−'+r.off+'%' : '+'+money(r.gift),l('最多 '+r.capacity+' 团',r.capacity+' groups max'),
    r.card_rate && l('团卡 '+r.card_rate+'%', 'Card '+r.card_rate+'%'),
    r.relay && l('接力翻牌','Relay'), r.shared && l('全团翻牌','Group roll'),
    r.leader && l('团长抽奖','Host draw'), r.report && l('战报','Report'),
    r.permanent_aff && l('永久 AFF','Permanent AFF')].filter(Boolean).join(' · ')
}
async function run(action?: () => Promise<void>, refreshTeams = true) {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await action?.()
    campaigns.value = (await apiClient.get<Campaign[]>(base)).data
    if (refreshTeams) managementKey.value++
  } catch (e) {
    error.value = (e as { message?: string })?.message || l('操作失败，请刷新重试','Failed to update. Refresh and retry.')
  } finally { busy.value = false }
}
function save() {
  if (duplicatePrize.value) return
  void run(async () => {
    const body: Rules = {
      title: draft.title.trim(), kind: draft.kind, currency: draft.currency, face: cents(draft.face),
      limit: draft.limit, start: preservedDate(draft.start,editing.value?.rules.start), end: preservedDate(draft.end,editing.value?.rules.end),
      off: draft.kind === 'discount' ? draft.off : 0,
      gift: draft.kind === 'fixed' ? cents(draft.gift) : 0,
      size: isDraw.value ? 0 : draft.size, hours: isDraw.value ? 0 : draft.hours,
      capacity: isDraw.value ? 0 : draft.capacity,
      sprint_minutes: !isDraw.value && draft.sprint ? draft.sprintMinutes : 0,
      card_rate: !isDraw.value && draft.card ? draft.cardRate : 0,
      relay: !isDraw.value && draft.relay, shared: !isDraw.value && draft.shared,
      leader: !isDraw.value && draft.leader, report: !isDraw.value && draft.report,
      permanent_aff: !isDraw.value && draft.permanentAff,
      prizes: isDraw.value ? draft.prizes.map(p => ({ cents: cents(p.credit),count:p.count })) : []
    }
    const original = editing.value
    if (original) {
      if (original.enabled && !window.confirm(l('保存后，活动的新规则将立即生效。已发奖励不会重置。继续保存？', 'New terms will take effect immediately. Issued rewards are preserved. Save changes?'))) return
      await apiClient.put(base+'/'+original.id,{revision:original.revision,rules:body})
      editing.value = undefined
    } else {
      await apiClient.post(base,body)
    }
    creating.value = false
    draft.title = ''
    Object.assign(draft, { sprint:false, card:false, relay:false, shared:false, leader:false, report:false, permanentAff:true })
  })
}
function toggle(item: Campaign) {
  const verb = item.enabled ? l('暂停','Pause') : l('开启','Enable')
  if (!window.confirm(verb + ' “' + item.rules.title + '” ?')) return
  void run(async () => { await apiClient.put(`${base}/${item.id}/enabled`,{ enabled: !item.enabled }) })
}
onMounted(() => void run())
</script>

<template>
  <section class="card space-y-4 p-5">
    <header class="flex flex-wrap items-center justify-between gap-3">
      <h2 class="font-semibold">{{ l('充值活动','Top-up campaigns') }}</h2>
      <div class="flex flex-wrap gap-2">
        <button class="btn btn-secondary" :aria-expanded="allTeams" :disabled="busy" @click="showAllTeams">{{ allTeams?l('收起全部拼团','Collapse groups'):l('全部拼团','All groups') }}</button>
        <button class="btn btn-secondary" :disabled="busy" @click="run()">{{ l('刷新','Refresh') }}</button>
        <button class="btn btn-primary" :disabled="busy" @click="toggleForm">{{ creating? l('取消','Cancel') : l('新建活动','New campaign') }}</button>
      </div>
    </header>
    <RechargeTeams v-if="allTeams" :key="managementKey" @changed="run(undefined,false)" />
    <p v-if="error" class="text-sm text-red-500" role="alert">{{ error }}</p>
    <form id="recharge-draft" v-if="creating" class="space-y-4" @submit.prevent="save">
      <div v-if="editing" class="space-y-1 break-words rounded-xl bg-blue-50 p-4 text-sm text-blue-900 dark:bg-blue-950/40 dark:text-blue-200">
        <strong>{{ l('编辑活动','Edit campaign') }} #{{ editing.id }} · {{ editing.rules.title }}</strong>
        <p v-if="groupLocked">{{ l('已有拼团或团卡。可以改名、延长活动、增加开团数和每人上限。原团期限不会改变。','Existing groups keep their deadlines. You can rename, extend the campaign or increase capacity and limits.') }}</p>
        <p v-else-if="editing.awaiting_draw">{{ l('仍有待结算订单，奖池和次数上限暂时锁定。新门槛仅适用于新订单。','Pending draws lock the pool and limit. The new threshold applies only to new orders.') }}</p>
        <p v-else-if="editing.bound">{{ l('修改门槛只影响新订单。填写奖项总份数，保存时会自动扣除已抽取的份数。','The threshold applies to new orders. Enter totals including all drawn tickets.') }}</p>
      </div>
      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2 lg:grid-cols-4">
        <label>{{ l('活动名称','Public title') }}<input v-model="draft.title" class="input" required maxlength="64" /></label>
        <label>{{ l('活动类型','Type') }}<select v-model="draft.kind" :disabled="!!editing?.bound" class="input"><option v-for="(label,key) in kinds" :key="key" :value="key">{{ label }}</option></select></label>
        <label>{{ l('支付币种','Currency') }}<select v-model="draft.currency" :disabled="!!editing?.bound" class="input"><option>CNY</option><option>USD</option></select></label>
        <label>{{ isDraw ? l('单笔每满','One draw per') : l('充值原价','Face amount') }}<input v-model.number="draft.face" :disabled="groupLocked" class="input" type="number" min="0.01" step="0.01" required /></label>
        <template v-if="!isDraw">
          <label v-if="draft.kind === 'discount'">{{ l('减免百分比（10 为九折）','Percent off') }}<input v-model.number="draft.off" :disabled="groupLocked" class="input" type="number" min="1" max="99" required /></label>
          <label v-else>{{ l('成团每人赠送 USD','Bonus per member, USD') }}<input v-model.number="draft.gift" :disabled="groupLocked" class="input" type="number" min="0.01" step="0.01" required /></label>
          <label>{{ l('成团人数','Members') }}<input v-model.number="draft.size" :disabled="groupLocked" class="input" type="number" :min="draft.relay ? 3 : 2" max="50" required /></label>
          <label>{{ l('成团时限（小时）','Group window (hours)') }}<input v-model.number="draft.hours" :disabled="groupLocked" class="input" type="number" min="1" max="168" required /></label>
          <label>{{ l('最多成团数','Max groups') }}<input v-model.number="draft.capacity" class="input" type="number" :min="groupLocked ? editing?.rules.capacity : 1" max="100000" required /></label>
        </template>
        <label>{{ l('每人次数上限','Per user limit') }}<input v-model.number="draft.limit" :disabled="editing?.awaiting_draw" class="input" type="number" :min="groupLocked ? editing?.rules.limit : 1" :max="isDraw ? 100 : 10000" required /></label>
        <label>{{ l('开始时间（本地）','Starts (local)') }}<input v-model="draft.start" :disabled="!!editing?.bound" class="input" type="datetime-local" required /></label>
        <label>{{ l('结束时间（本地）','Ends (local)') }}<input v-model="draft.end" class="input" type="datetime-local" required /></label>
      </div>
      <fieldset v-if="!isDraw" :disabled="groupLocked" class="space-y-2 rounded-xl border border-gray-200 p-4 dark:border-dark-600">
        <p class="text-sm">{{ l('默认仅邀请。活动保存后可单独开放广场，团长或管理员确认上架后才会公开。开团前需配置短链。','Invite-only by default. Only explicitly listed groups appear in the plaza. Hosting requires short links.') }}</p>
        <label class="sprint-toggle"><input v-model="draft.sprint" type="checkbox" />
          {{ l('限时翻倍 · 全员成团奖励 ×2','Double the group bonus for a fast finish') }}
        </label>
        <template v-if="draft.sprint">
          <label>{{ l('开团后的翻倍时限（分钟）','Double bonus window (minutes)') }}
            <input v-model.number="draft.sprintMinutes" class="input" type="number" min="1" :max="draft.hours*60-1" required />
          </label>
          <p class="text-sm">{{ l('限时内全员付款，成团时每人的额外奖励翻倍。基础到账不变。错过翻倍仍可正常成团，两个时限都不超过活动截止时间。','Every member must pay within this window. Only the group bonus doubles. Standard rewards still apply after the window. Both deadlines are capped at campaign end.') }}</p>
          <p v-if="draft.kind === 'fixed'" class="font-semibold">{{ l('每人成团赠金','Bonus per member') }} {{ money(cents(draft.gift)) }} → {{ money(cents(draft.gift)*2) }}</p>
          <p v-else class="font-semibold">{{ l('限时内成团，每人补发原价额度与折后额度之差的两倍。','Fast groups receive twice the difference in credits between full and discounted prices.') }}</p>
        </template>
        <div class="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
          <label class="sprint-toggle"><input v-model="draft.card" name="card" type="checkbox" />{{ l('普通充值掉落开团卡','Drop group cards on regular top-ups') }}</label>
          <label class="sprint-toggle"><input v-model="draft.relay" name="relay" type="checkbox" />{{ l('第 2 人接力翻牌（至少 3 人团）','Relay at member 2 (3+ members)') }}</label>
          <label class="sprint-toggle"><input v-model="draft.shared" name="shared" type="checkbox" />{{ l('满员全团翻牌','Full group roll') }}</label>
          <label class="sprint-toggle"><input v-model="draft.leader" name="leader" type="checkbox" />{{ l('团长专属抽奖','Extra host draw') }}</label>
          <label class="sprint-toggle"><input v-model="draft.report" name="report" type="checkbox" />{{ l('分享匿名战报','Share anonymous report') }}</label>
          <label class="sprint-toggle"><input v-model="draft.permanentAff" name="permanent_aff" type="checkbox" />{{ l('分享者永久 AFF','Permanent referral for sharer') }}</label>
        </div>
        <template v-if="draft.card">
          <label>{{ l('团卡掉落概率 %','Card chance %') }}<input v-model.number="draft.cardRate" type="number" min="1" max="100" class="input" required /></label>
          <p class="text-sm">{{ l('仅持卡人可开团。普通充值实付本金达到原价可抽卡，每笔最多一张。使用原订单开团，无需再付。发卡上限等于最多成团数，同币种同期概率合计不超过 100%。','Card-only hosting. Regular principal must reach face value. One card per order, no second payment. Cards are capped at max groups. Combined rates may not exceed 100% per currency.') }}</p>
        </template>
        <p v-if="draft.relay || draft.shared" class="text-sm">{{ l('每次独立翻牌，冲刺与两次翻牌只取最高倍数。','Each roll is independent. Only the highest sprint or roll applies.') }} 1× 70% · 1.2× 20% · 1.5× 9% · 3× 1%</p>
        <p v-if="draft.leader" class="text-sm">{{ l('团长成团后独立加奖，按基础赠金计算。','Independent host draw on completion, based on the base group bonus.') }} 0 70% · +0.2× 20% · +0.5× 9% · +2× 1%</p>
        <p v-if="draft.permanentAff" class="text-sm">{{ l('需开启系统邀请返利。新用户注册永久归其所用短链的分享者。返佣比例、冻结期和单人上限沿用系统设置。','Requires referrals. Registrations belong to the personal link owner indefinitely. System rates, freezes and caps still apply.') }}</p>
      </fieldset>
      <fieldset v-if="isDraw" class="space-y-2" :disabled="editing?.awaiting_draw">
        <div v-for="(prize,i) in draft.prizes" :key="i" class="flex flex-wrap items-end gap-3">
          <label>{{ l('额度 USD（0 为未中奖）','USD credit (0 for no prize)') }}<input v-model.number="prize.credit" :disabled="prize.used>0" class="input" type="number" min="0" step="0.01" required /></label>
          <label>{{ l('总份数','Total count') }}<input v-model.number="prize.count" class="input" type="number" :min="Math.max(1,prize.used)" required /></label>
          <span v-if="editing" class="text-sm">{{ l('已抽','Drawn') }} {{ prize.used }} · {{ l('剩余','Remaining') }} {{ Math.max(0,prize.count-prize.used) }}</span>
          <button type="button" class="btn btn-secondary" :disabled="draft.prizes.length===1 || prize.used>0" @click="draft.prizes.splice(i,1)">{{ l('移除','Remove') }}</button>
        </div>
        <button type="button" class="btn btn-secondary" :disabled="draft.prizes.length >= 20" @click="draft.prizes.push({ credit:0,count:1,used:0 })">{{ l('添加奖项','Add prize') }}</button>
        <p v-if="duplicatePrize" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ l('奖项额度不能重复。同一额度请直接修改总份数。','Use a unique amount for each prize. To add more of the same prize, change its total count.') }}</p>
        <p class="text-sm">{{ l('从剩余份数中等概率抽取。请核对开放地区的活动规则后再开启。','Uniform sampling without replacement. Review regional rules before activation.') }}</p>
      </fieldset>
      <strong v-if="draft.kind !== 'discount'">{{ l('最大发放额度','Maximum credit') }} {{ money(budget) }}</strong>
      <strong v-else>{{ l('最大发放额度为单人原价与折后到账差额的','Max credit in multiples of the base discount credit') }} {{ maxUnits }}×</strong>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ editing ? l('保存会更新原活动，保留启停状态和历史发放记录。','The campaign keeps its current status and payment history.') : l('新活动默认关闭。暂停后停止接收新订单，已绑定的订单继续结算。','New campaigns are disabled. Pausing stops new orders. Existing orders still settle.') }}</p>
      <button type="submit" class="btn btn-primary" :disabled="busy || !draft.title.trim() || duplicatePrize">{{ editing ? l('保存修改','Save changes') : l('保存活动','Save campaign') }}</button>
    </form>
    <p v-if="!campaigns.length && !busy && !creating" class="text-sm text-gray-600 dark:text-gray-300">{{ l('暂无活动','No campaigns yet') }}</p>
    <article v-for="item in campaigns" :key="item.id" class="flex flex-wrap items-center justify-between gap-3 border-t border-gray-200 pt-4 dark:border-dark-600">
      <div class="min-w-0 space-y-1 break-words">
        <strong class="break-words">{{ item.rules.title }}</strong> · {{ kinds[item.rules.kind] }} · {{ item.rules.currency }} {{ item.rules.face/100 }}
        <p class="text-sm">{{ terms(item.rules) }} · {{ l('每人上限','Limit') }} {{ item.rules.limit }}</p>
        <p v-if="item.rules.sprint_minutes" class="text-sm font-medium">{{ l('限时翻倍','Double bonus') }} · {{ item.rules.sprint_minutes }} min · {{ l('已翻倍团数','Fast groups') }} {{ item.sprint_wins }}</p>
        <p class="text-xs text-gray-600 dark:text-gray-300">{{ new Date(item.rules.start).toLocaleString() }} – {{ new Date(item.rules.end).toLocaleString() }}</p>
        <p class="text-sm">
          {{ l('参与订单','Orders') }} {{ item.paid }} ·
          <template v-if="item.rules.kind==='draw'">{{ l('已抽','Drawn') }} {{ item.draws }}</template>
          <template v-else>{{ l('成团 / 开团','Full / Started') }} {{ item.won }} / {{ item.opened }}
            · {{ l('进行中','Active') }} {{ item.active ?? 0 }} · {{ l('结算中','Settling') }} {{ item.settling ?? 0 }} · {{ l('已设公开','Listed') }} {{ item.listed ?? 0 }}</template>
          <template v-if="item.rules.card_rate"> · {{ l('已发团卡','Cards issued') }} {{ item.cards }}</template>
          · {{ l('系统已发放','Campaign credits') }} {{ money(item.credited) }} · {{ l('待发','Pending') }} {{ item.pending }}
        </p>
      </div>
      <button :disabled="busy" class="btn" :class="item.enabled?'btn-secondary':'btn-primary'" @click="toggle(item)">{{ item.enabled ? l('暂停','Pause') : l('开启','Enable') }}</button>
      <div class="flex w-full flex-wrap items-center gap-2">
        <template v-if="item.rules.kind!=='draw'">
          <button class="btn btn-secondary" :aria-expanded="expanded===item.id" @click="manage(item.id)">{{ expanded===item.id?l('收起拼团','Collapse'):l('管理拼团','Manage groups') }}</button>
          <button class="btn btn-secondary" :disabled="busy" :aria-pressed="!!item.plaza_enabled" @click="togglePlaza(item)">
            <span class="mr-2 inline-block h-2 w-2 rounded-full" :class="item.plaza_enabled?'bg-emerald-500':'bg-gray-400'"></span>
            {{ item.plaza_enabled?l('关闭拼团广场','Close plaza'):l('开放拼团广场','Open plaza') }}
          </button>
        </template>
        <button v-if="item.revision != null" class="btn btn-secondary" :disabled="busy" @click="copyCampaign(item,true)">{{ l('编辑活动','Edit campaign') }}</button>
        <button v-if="item.revision != null" class="btn btn-secondary" :aria-expanded="awards===item.id" @click="awards=awards===item.id?undefined:item.id">{{ awards===item.id ? l('收起记录','Hide records') : l('赠送记录','Reward history') }}</button>
        <button class="btn btn-secondary" :disabled="busy" @click="copyCampaign(item)">{{ l('复制为新活动','Duplicate campaign') }}</button>
      </div>
      <RechargeRewards v-if="awards===item.id" :key="'rewards-'+managementKey" :campaign="item.id" />
      <RechargeTeams v-if="expanded===item.id" :key="managementKey" :campaign="item" @changed="run(undefined,false)" />
    </article>
  </section>
</template>

<style scoped>
label.sprint-toggle { display:flex;align-items:center;gap:8px; font-weight:600; }
label { display:grid; gap:6px; min-width:0; font-size:14px; }
.input { width:100%; min-width:0; }
</style>
