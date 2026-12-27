<script setup lang="ts">
import { ref, reactive, onMounted, onUnmounted, computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'

type Campaign = { id:number; plaza_enabled?:boolean; enabled:boolean; rules:{title?:string; size:number;currency:string;end:string} }
type Member = { out_trade_no?:string; user_id:number; email:string; order_id:number; state:string; status:string; paid_at?:string; credited:number; pending:number; makeup?:number; makeup_at?:string; makeup_conflict?:boolean }
type Team = {
  campaign:Campaign; server_now?:string;
  id:string; host_id:number; host_email:string; revision:number; listing:'public'|'private'|'hidden'
  released:Pick<Member,'order_id'|'user_id'|'status'|'paid_at'|'out_trade_no'>[]|null
  state:'opening'|'open'|'settling'|'won'|'expired'|'unstarted'; created_at:string; opened_at?:string; expires:string; sprint_until?:string
  sprint_won:boolean; won_at?:string; paid:number; reserved:number; members:Member[]|null; credited:number; pending:number
  note:string; price:{ pay:number; credit:number; extra:number }
  events:{actor_role:string; actor_id:number; created_at:string; action:string; changes:Record<string,unknown>}[]|null
}
const props=defineProps<{ campaign?:Campaign }>()
const emit = defineEmits<{ changed:[] }>()
const {locale}=useI18n()
const l=(cn:string,en:string)=>locale.value.startsWith('zh')?cn:en
const tabs=computed(()=>({
  '':l('全部','All'),open:l('进行中','Active'),opening:l('待开团','Pending'),settling:l('结算中','Settling'),ended:l('已结束','Ended'),won:l('已成团','Successful'),expired:l('未成团','Unfilled'),unstarted:l('未开团','Never started')
}))
const visibility=computed(()=>({public:l('公开','Public'),private:l('仅邀请','Private'),hidden:l('已强制下架','Hidden by admin')}))
const time=(v?:string)=>v?new Date(v).toLocaleString(): '—'
const makeup=(row:Team)=>row.members?.reduce((sum,m)=>sum+(m.makeup??0),0)??0
const hasConflict=(row:Team)=>row.members?.some(m=>m.makeup_conflict)
const money=(v:number)=>'$'+(v/100).toFixed(2)
const local=(v?:string)=>v?new Date(Date.parse(v)-new Date(v).getTimezoneOffset()*60000).toISOString().slice(0,19):''
const teamsPath=(id:number)=>'/admin/payment/campaigns/'+id+'/teams'
const path=props.campaign ? teamsPath(props.campaign.id) : '/admin/payment/teams'
const listing=ref('')
const capHint=ref('')
let clockOffset=0
const list=ref<Team[]>([])
const state=ref('')
const q=ref('')
const page=ref(1)
const total=ref(0)
const loading=ref(false)
const saving=ref(false)
const error=ref('')
const notice=ref('')
const editing=ref('')
const draft=reactive({ expires:'',sprint:'',note:'',listing:'private',reason:'' })
let generation=0
onUnmounted(()=>{generation++})
async function load(n=1){
  const ticket=++generation
  loading.value=true
  editing.value=''
  error.value=''
  capHint.value=''
  try{
    const {data}=await apiClient.get<{items:Team[];total:number}>(path,{params:{page:n,state:state.value,q:q.value.trim(),...(listing.value?{listing:listing.value}:{})}})
    if(ticket!==generation)return
    if(n>1 && !data.items.length){await load(1);return}
    page.value=n
    total.value=data.total
    const server=Date.parse(data.items[0]?.server_now||'')
    clockOffset=Number.isFinite(server)?server-Date.now():0
    list.value=data.items.map(row=>{
      const campaign=props.campaign ?? row.campaign
      if(!campaign?.id||!campaign.rules)throw new Error(l('请刷新获取活动信息','Please refresh campaign data'))
      return {...row,campaign}
    })
  }catch(e){
    if(ticket===generation){list.value=[];total.value=0;error.value=(e as Error).message||l('查询失败','Query failed')}
  }finally{if(ticket===generation)loading.value=false}
}
function edit(row:Team){
  error.value=''
  notice.value=''
  capHint.value=''
  editing.value=editing.value===row.id?'':row.id
  Object.assign(draft,{expires:local(row.expires),sprint:local(row.sprint_until),note:row.note,listing:row.listing,reason:''})
}
function extend(row:Team,which:'sprint'|'expires',minutes:number){
  const start=Math.max(Date.now()+clockOffset,Date.parse(draft[which])||0)
  const limit=Math.min(Date.parse(row.campaign.rules.end),which==='sprint'?Date.parse(draft.expires):Infinity)
  const requested=start+minutes*60000
  if(!Number.isFinite(limit)){capHint.value=l('请先设置有效的成团截止时间','Set a valid group deadline first');return}
  capHint.value=requested>limit?l('已到可延长的最晚时间，请核对成团和活动截止时间。','Reached the latest allowed time. Check both deadlines.'):''
  if(limit>start)draft[which]=local(new Date(Math.min(limit,requested)).toISOString())
}
function describe(event:NonNullable<Team['events']>[number]){
  const names:Record<string,string>={expires:l('成团截止','Deadline'),sprint_until:l('翻倍截止','Double deadline'),note:l('内部备注','Note'),listing:l('展示','Listing')}
  return Object.entries(event.changes).map(([k,v])=>{
    if(!Array.isArray(v))return String(v)
    const format=(item:string)=>k==='listing'?visibility.value[item as Team['listing']]:k==='note'?item||'—':time(item)
    return (names[k]||k)+' '+v.map(format).join(' → ')
  }).join(' · ')
}
async function save(row:Team,close=false){
  if(saving.value)return
  error.value=''
  const changes:Record<string,unknown>={revision:row.revision,reason:draft.reason.trim()}
  if(close){
    if(!draft.reason.trim()){error.value=l('请先填写结束原因','Enter a closing reason first');return}
    if(!window.confirm(l('确认提前结束此团？已付款 '+row.paid+' 人，保留本金，不发成团赠金。该操作不可恢复。','Close this group now? Paid credits are kept, no completion bonus. This cannot be undone.')))return
    changes.close=true
    changes.paid=row.paid
  }else{
    if(row.state==='open'){
      const expires=Date.parse(draft.expires)
      const sprint=Date.parse(draft.sprint)
      if(!Number.isFinite(expires)||expires>Date.parse(row.campaign.rules.end)||expires<Date.parse(local(row.expires))){
        error.value=l('成团时间只能延长到活动结束前。','The deadline may only be extended up to campaign end.');return
      }
      if(row.sprint_until && draft.sprint!==local(row.sprint_until) && (!Number.isFinite(sprint)||sprint<=Math.max(Date.parse(row.sprint_until),Date.now()+clockOffset)||sprint>expires)){
        error.value=l('翻倍时间须晚于当前和原截止时间，且不能超过成团截止。','Extend the double bonus past now and the previous deadline, up to the group deadline.');return
      }
    }
    if(draft.note.trim()!==row.note)changes.note=draft.note.trim()
    if(draft.listing!==row.listing)changes.listing=draft.listing
    if(draft.expires!==local(row.expires)&&draft.expires)changes.expires=new Date(draft.expires).toISOString()
    if(draft.sprint!==local(row.sprint_until)&&draft.sprint)changes.sprint_until=new Date(draft.sprint).toISOString()
    if(Object.keys(changes).length===2){error.value=l('请先修改设置','No changes');return}
    const summary=[l('确认修改本团设置？','Save changes for this group?'),row.campaign.rules.title,'#'+row.id.slice(0,8)+' · '+row.host_email,
      changes.expires&&l('成团截止 ','Deadline ')+time(String(changes.expires)),
      changes.sprint_until&&l('翻倍截止 ','Double until ')+time(String(changes.sprint_until)),
      changes.listing&&l('展示 ','Visibility ')+visibility.value[draft.listing as Team['listing']],
      changes.listing==='public'&&l('符合条件的用户可直接参团。','Eligible customers can join directly.'),
      changes.sprint_until&&l('新翻倍期限适用于本团所有成员。','The new double bonus window applies to all members.')].filter(Boolean)
    if(!window.confirm(summary.join('\n')))return
  }
  saving.value=true
  try{
    await apiClient.put(teamsPath(row.campaign.id)+'/'+row.id,changes)
    emit('changed')
    notice.value=close?l('已提前结束','Closed'):l('已保存本团设置','Group updated')
    await load(page.value)
  }catch(e){error.value=(e as Error).message||l('更新失败，请刷新','Update failed. Please refresh.')}
  finally{saving.value=false}
}
onMounted(()=>void load())
</script>

<template>
  <div class="w-full min-w-0 space-y-3 rounded-xl bg-gray-50 p-3 text-sm dark:bg-dark-900">
    <form class="flex flex-wrap gap-2" @submit.prevent="!saving && load()">
      <select v-model="state" aria-label="Status" class="input !w-auto" :disabled="saving" @change="load()">
        <option v-for="(text,id) in tabs" :key="id" :value="id">{{ text }}</option>
      </select>
      <select v-model="listing" aria-label="Visibility" class="input !w-auto" :disabled="saving" @change="load()">
        <option value="">{{ l('全部展示状态','All visibility') }}</option>
        <option v-for="(text,key) in visibility" :key="key" :value="key">{{ text }}</option>
      </select>
      <input v-model="q" type="search" maxlength="256" class="input min-w-0 flex-1 basis-64" :placeholder="l('团号、邀请短链、订单号、用户 ID 或邮箱','Group, link, order, user ID or email')" />
      <button class="btn btn-secondary" :disabled="saving||loading">{{ loading?l('查询中…','Loading…'):l('查询 / 刷新','Search / Refresh') }}</button>
    </form>
    <p v-if="notice" role="status" class="text-emerald-600">{{ notice }}</p>
    <p v-if="error && !editing" role="alert" class="text-red-500">{{ error }}</p>
    <p v-else-if="!loading && !list.length" class="py-3 text-center text-gray-500">{{ l('没有符合条件的拼团','No groups match this filter') }}</p>
    <div v-for="row in list" :key="row.id" class="rounded-xl border border-gray-200 bg-white p-3 dark:border-dark-600 dark:bg-dark-800">
      <p v-if="!campaign" class="mb-2 break-words text-xs font-semibold text-gray-500 dark:text-dark-400">#{{ row.campaign.id }} · {{ row.campaign.rules.title }}</p>
      <div class="flex flex-wrap items-center gap-2">
        <b class="rounded-lg px-2 py-1" :class="row.state==='open'?'bg-blue-500/10 text-blue-500':row.state==='won'?'bg-emerald-500/10 text-emerald-600':'bg-gray-500/10'">{{ tabs[row.state] }}</b>
        <strong>{{ row.paid }}/{{ row.campaign.rules.size }} {{ l('已计入','counted') }}</strong>
        <span v-if="row.reserved" class="text-amber-600">{{ row.reserved }} {{ l('待确认','pending') }}</span>
        <span v-if="row.state==='open'">{{ visibility[row.listing] }} {{ row.listing==='public'&&(!row.campaign.plaza_enabled || !row.campaign.enabled)?l('（广场已关）','(plaza off)'):'' }}</span>
        <span v-if="row.state==='won' && row.sprint_until">{{ row.sprint_won?l('限时翻倍成功','Double earned'):l('未赶上翻倍','Outside double window') }}</span>
        <span v-if="makeup(row)" class="font-medium text-emerald-600">{{ l('已补发','Manual credit') }} +{{ money(makeup(row)) }}</span>
        <span v-if="hasConflict(row)" class="font-medium text-amber-600">{{ l('补发归属待核对','Review manual credits') }}</span>
        <button class="btn btn-secondary ml-auto" :disabled="saving||loading" @click="edit(row)">{{ editing===row.id?l('收起','Collapse'):l('详情 / 编辑','View / Edit') }}</button>
      </div>
      <p v-if="row.state==='settling'" class="mt-2 text-sm text-amber-600">{{ l('已收到付款，等待入账或退款结果。结算前不能改期、提前结束或发放赠金。','Payment received. Awaiting balance credits or refund decisions. Deadline changes and early closure are locked.') }}</p>
      <div class="mt-2 flex flex-wrap items-center gap-x-3 gap-y-1">
        <p class="min-w-0 break-all">{{ l('团长','Host') }} #{{ row.host_id }} · {{ row.host_email }}</p>
        <strong class="whitespace-nowrap tabular-nums">{{ row.campaign.rules.currency }} {{ (row.price.pay/100).toFixed(2) }}</strong>
      </div>
      <div class="my-2 grid grid-cols-1 gap-x-4 gap-y-1 text-xs text-gray-500 dark:text-dark-400 sm:grid-cols-2">
        <span>{{ row.opened_at?l('开团','Started'):l('创建','Created') }} {{ time(row.opened_at || row.created_at) }}</span>
        <span>{{ l('成团截止','Deadline') }} {{ time(row.expires) }}</span>
        <span v-if="row.sprint_until" class="font-medium text-amber-600">{{ l('翻倍截止','Double until') }} {{ time(row.sprint_until) }}</span>
        <span v-if="row.won_at">{{ l('实际成团','Completed') }} {{ time(row.won_at) }}</span>
      </div>
      <p class="select-all break-words font-mono text-xs text-gray-500">{{ row.id }}</p>
      <div v-if="editing===row.id" class="mt-3 space-y-3 border-t pt-3 dark:border-dark-600">
        <p>{{ l('系统赠金','Campaign bonuses') }} · {{ l('已到账','Credited') }} {{ money(row.credited) }} · {{ l('待发','Pending') }} {{ money(row.pending) }}</p>
        <p v-if="makeup(row)" class="font-semibold text-emerald-600">{{ l('人工补发','Manual credit') }} {{ money(makeup(row)) }} · {{ hasConflict(row) ? l('已核实赠金合计','Verified bonuses') : l('实际赠金合计','Total credited bonuses') }} {{ money(row.credited+makeup(row)) }}</p>
        <div v-for="m in row.members" :key="m.order_id" class="rounded-lg bg-gray-50 p-2 dark:bg-dark-900">
          <p class="break-all">#{{ m.user_id }} {{ m.email }} · PAY-{{ m.order_id }} · {{ m.status }}</p>
          <p v-if="m.out_trade_no" class="break-all text-xs">{{ l('商户订单号','Merchant order') }} {{ m.out_trade_no }}</p>
          <p class="text-xs">{{ l('付款时间','Payment') }} {{ time(m.paid_at) }} · {{ l('赠金','Bonus') }} {{ money(m.credited) }}
            <span v-if="m.pending"> · {{ l('待发','Pending') }} {{ money(m.pending) }}</span>
            <span v-if="m.makeup" class="text-emerald-600"> · {{ l('人工补发','Manual credit') }} +{{ money(m.makeup) }} {{ time(m.makeup_at) }} · {{ l('合计到账','Total credited') }} {{ money(m.credited+m.makeup) }}</span>
            <span v-if="m.makeup_conflict" class="block text-amber-600">{{ l('同一笔补发关联了多个订单，未计入合计。请先核对余额记录，避免重复补发。','One credit matches multiple orders and is excluded from totals. Check balance history before issuing any further credit.') }}</span>
          </p>
        </div>
        <details v-if="row.released?.length" class="text-xs text-gray-500">
          <summary class="cursor-pointer">{{ l('未占位订单（最多显示 20 条）','Released orders (up to 20)') }}</summary>
          <p v-for="entry in row.released" :key="entry.order_id" class="mt-2">PAY-{{ entry.order_id }} · #{{ entry.user_id }} · {{ entry.status }} · {{ time(entry.paid_at) }} {{ entry.out_trade_no }}</p>
        </details>
        <form class="space-y-3" @submit.prevent="save(row)">
          <template v-if="row.state==='open'">
            <div class="grid gap-3 md:grid-cols-2">
              <label>{{ l('成团截止（本地时间）','Deadline (local)') }}
                <input v-model="draft.expires" type="datetime-local" required step="1" :min="local(row.expires)" :max="local(row.campaign.rules.end)" class="input" />
                <button type="button" class="text-left text-blue-500" @click="extend(row,'expires',60)">+1 {{ l('小时','hour') }}</button>
              </label>
              <label v-if="row.sprint_until">{{ l('翻倍截止（本地时间）','Double deadline (local)') }}
                <input v-model="draft.sprint" required class="input" type="datetime-local" step="1" :min="local(row.sprint_until)" :max="draft.expires" />
                <span class="flex gap-3"><button v-for="n in [15,60,180]" :key="n" class="text-blue-500" type="button" @click="extend(row,'sprint',n)">+{{ n }} {{ l('分钟','min') }}</button></span>
              </label>
            </div>
            <p class="text-xs text-gray-500">{{ l('仅可延长，已过的翻倍时间从当前时间续加。已创建的待付订单仍按原付款期限。','Extensions start from the later of now and the old deadline. Existing checkout deadlines stay unchanged.') }}</p>
            <p class="text-xs">{{ l('活动截止','Campaign ends') }} {{ time(row.campaign.rules.end) }}</p>
            <p v-if="capHint" role="status" class="text-amber-600">{{ capHint }}</p>
            <label>{{ l('广场展示','Visibility') }}
              <select v-model="draft.listing" class="input">
                <option v-for="(text,key) in visibility" :key="key" :value="key" :disabled="key==='public'&&(!row.campaign.plaza_enabled||!row.campaign.enabled)">{{ text }}</option>
              </select>
            </label>
          </template>
          <label>{{ l('内部备注','Admin note') }}<input v-model="draft.note" maxlength="200" class="input" /></label>
          <label v-if="row.state==='open'">{{ l('操作原因（提前结束必填）','Reason (required for early closure)') }}<input v-model="draft.reason" maxlength="200" class="input" /></label>
          <p v-if="error" role="alert" class="text-red-500">{{ error }}</p>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-primary" :disabled="saving||loading">{{ l('保存本团修改','Save this group') }}</button>
            <button v-if="row.state==='open'" type="button" class="btn btn-secondary ml-auto text-red-500" :disabled="saving||!!row.reserved" @click="save(row,true)">{{ l('提前结束','End early') }}</button>
          </div>
        </form>
        <details v-if="row.events?.length">
          <summary class="cursor-pointer">{{ l('最近操作记录','Recent changes') }}</summary>
          <p v-for="ev in row.events" :key="ev.created_at" class="mt-2 break-words text-xs">{{ time(ev.created_at) }} · {{ ev.actor_role }} #{{ ev.actor_id }} · {{ ev.action }} · {{ describe(ev) }}</p>
        </details>
      </div>
    </div>
    <footer v-if="total" class="flex items-center justify-end gap-2">
      <span>{{ total }} {{ l('个团','groups') }} · {{ page }}/{{ Math.ceil(total/15) }}</span>
      <button class="btn btn-secondary" :disabled="loading||saving||page<=1" @click="load(page-1)">{{ l('上一页','Previous') }}</button>
      <button class="btn btn-secondary" :disabled="loading||saving||page*15>=total" @click="load(page+1)">{{ l('下一页','Next') }}</button>
    </footer>
  </div>
</template>
<style scoped>
label{display:grid;gap:6px;min-width:0}
input,select{min-width:0}
</style>
