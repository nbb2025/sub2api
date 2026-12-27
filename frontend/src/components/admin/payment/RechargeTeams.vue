<script setup lang="ts">
import { ref, reactive, onMounted, onUnmounted, computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'

type Member = { user_id:number; email:string; order_id:number; state:string; status:string; paid_at?:string; credited:number; pending:number; makeup?:number }
type Team = {
  id:string; host_id:number; host_email:string; revision:number; listing:'public'|'private'|'hidden'
  released:Pick<Member,'order_id'|'user_id'|'status'|'paid_at'>[]|null
  state:'opening'|'open'|'won'|'expired'|'unstarted'; created_at:string; opened_at?:string; expires:string; sprint_until?:string
  sprint_won:boolean; won_at?:string; paid:number; reserved:number; members:Member[]|null; credited:number; pending:number
  note:string; price:{ pay:number; credit:number; extra:number }
  events:{actor_role:string; actor_id:number; created_at:string; action:string; changes:Record<string,unknown>}[]|null
}
const props=defineProps<{ campaign:{ id:number; plaza_enabled?:boolean; enabled:boolean; rules:{size:number;currency:string;end:string} } }>()
const {locale}=useI18n()
const l=(cn:string,en:string)=>locale.value.startsWith('zh')?cn:en
const tabs=computed(()=>({
  '':l('全部','All'),open:l('进行中','Active'),opening:l('待开团','Pending'),ended:l('已结束','Ended'),won:l('已成团','Successful'),expired:l('未成团','Unfilled'),unstarted:l('未开团','Never started')
}))
const visibility=computed(()=>({public:l('公开','Public'),private:l('仅邀请','Private'),hidden:l('已强制下架','Hidden by admin')}))
const time=(v?:string)=>v?new Date(v).toLocaleString(): '—'
const money=(v:number)=>'$'+(v/100).toFixed(2)
const local=(v?:string)=>v?new Date(Date.parse(v)-new Date(v).getTimezoneOffset()*60000).toISOString().slice(0,19):''
const path='/admin/payment/campaigns/'+props.campaign.id+'/teams'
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
  try{
    const {data}=await apiClient.get<{items:Team[];total:number}>(path,{params:{page:n,state:state.value,q:q.value.trim()}})
    if(ticket!==generation)return
    if(n>1 && !data.items.length){await load(1);return}
    page.value=n
    total.value=data.total
    list.value=data.items
  }catch(e){
    if(ticket===generation){list.value=[];total.value=0;error.value=(e as Error).message||l('查询失败','Query failed')}
  }finally{if(ticket===generation)loading.value=false}
}
function edit(row:Team){
  error.value=''
  notice.value=''
  editing.value=editing.value===row.id?'':row.id
  Object.assign(draft,{expires:local(row.expires),sprint:local(row.sprint_until),note:row.note,listing:row.listing,reason:''})
}
function extend(which:'sprint'|'expires',minutes:number){
  const start=Math.max(Date.now(),Date.parse(draft[which])||0)
  const limit=Date.parse(which==='sprint'?draft.expires:props.campaign.rules.end)
  if(Number.isFinite(limit))draft[which]=local(new Date(Math.min(limit,start+minutes*60000)).toISOString())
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
    if(draft.note.trim()!==row.note)changes.note=draft.note.trim()
    if(draft.listing!==row.listing)changes.listing=draft.listing
    if(draft.expires!==local(row.expires)&&draft.expires)changes.expires=new Date(draft.expires).toISOString()
    if(draft.sprint!==local(row.sprint_until)&&draft.sprint)changes.sprint_until=new Date(draft.sprint).toISOString()
    if(Object.keys(changes).length===2){error.value=l('请先修改设置','No changes');return}
    if(!window.confirm(l('保存本团设置？已付款订单、原价和其他拼团保持不变。','Save changes for this group only?')))return
  }
  saving.value=true
  try{
    await apiClient.put(path+'/'+row.id,changes)
    notice.value=close?l('已提前结束','Closed'):l('已保存本团设置','Group updated')
    await load(page.value)
  }catch(e){error.value=(e as Error).message||l('更新失败，请刷新','Update failed. Please refresh.')}
  finally{saving.value=false}
}
onMounted(()=>void load())
</script>

<template>
  <div class="w-full min-w-0 space-y-3 rounded-xl bg-gray-50 p-3 text-sm dark:bg-dark-900">
    <form class="flex flex-wrap gap-2" @submit.prevent="load()">
      <select v-model="state" aria-label="Status" class="input !w-auto" :disabled="saving" @change="load()">
        <option v-for="(text,id) in tabs" :key="id" :value="id">{{ text }}</option>
      </select>
      <input v-model="q" type="search" maxlength="256" class="input min-w-0 flex-1 basis-64" :placeholder="l('团号、邀请短链、订单号、用户 ID 或邮箱','Group, link, order, user ID or email')" />
      <button class="btn btn-secondary" :disabled="saving||loading">{{ loading?l('查询中…','Loading…'):l('查询 / 刷新','Search / Refresh') }}</button>
    </form>
    <p v-if="notice" role="status" class="text-emerald-600">{{ notice }}</p>
    <p v-if="error && !editing" role="alert" class="text-red-500">{{ error }}</p>
    <p v-else-if="!loading && !list.length" class="py-3 text-center text-gray-500">{{ l('没有符合条件的拼团','No groups match this filter') }}</p>
    <div v-for="row in list" :key="row.id" class="rounded-xl border border-gray-200 bg-white p-3 dark:border-dark-600 dark:bg-dark-800">
      <div class="flex flex-wrap items-center gap-2">
        <b class="rounded-lg px-2 py-1" :class="row.state==='open'?'bg-blue-500/10 text-blue-500':row.state==='won'?'bg-emerald-500/10 text-emerald-600':'bg-gray-500/10'">{{ tabs[row.state] }}</b>
        <strong>{{ row.paid }}/{{ campaign.rules.size }} {{ l('已付','paid') }}</strong>
        <span v-if="row.reserved" class="text-amber-600">{{ row.reserved }} {{ l('待确认','pending') }}</span>
        <span v-if="row.state==='open'">{{ visibility[row.listing] }} {{ row.listing==='public'&&!campaign.plaza_enabled?l('（广场已关）','(plaza off)'):'' }}</span>
        <span v-if="row.state==='won' && row.sprint_until">{{ row.sprint_won?l('限时翻倍成功','Double earned'):l('未赶上翻倍','Outside double window') }}</span>
        <button class="btn btn-secondary ml-auto" :disabled="saving||loading" @click="edit(row)">{{ editing===row.id?l('收起','Collapse'):l('详情 / 编辑','View / Edit') }}</button>
      </div>
      <p class="mt-2 break-all">{{ l('团长','Host') }} #{{ row.host_id }} · {{ row.host_email }} · {{ campaign.rules.currency }} {{ (row.price.pay/100).toFixed(2) }}</p>
      <div class="my-2 grid grid-cols-1 gap-x-4 gap-y-1 text-xs text-gray-500 dark:text-dark-400 sm:grid-cols-2">
        <span>{{ row.opened_at?l('开团','Started'):l('创建','Created') }} {{ time(row.opened_at || row.created_at) }}</span>
        <span>{{ l('成团截止','Deadline') }} {{ time(row.expires) }}</span>
        <span v-if="row.sprint_until" class="font-medium text-amber-600">{{ l('翻倍截止','Double until') }} {{ time(row.sprint_until) }}</span>
        <span v-if="row.won_at">{{ l('实际成团','Completed') }} {{ time(row.won_at) }}</span>
      </div>
      <p class="break-all font-mono text-xs text-gray-500">{{ row.id }}</p>
      <div v-if="editing===row.id" class="mt-3 space-y-3 border-t pt-3 dark:border-dark-600">
        <p>{{ l('系统赠金','Campaign bonuses') }} · {{ l('已到账','Credited') }} {{ money(row.credited) }} · {{ l('待发','Pending') }} {{ money(row.pending) }}</p>
        <div v-for="m in row.members" :key="m.order_id" class="rounded-lg bg-gray-50 p-2 dark:bg-dark-900">
          <p class="break-all">#{{ m.user_id }} {{ m.email }} · PAY-{{ m.order_id }} · {{ m.status }}</p>
          <p class="text-xs">{{ l('付款时间','Payment') }} {{ time(m.paid_at) }} · {{ l('赠金','Bonus') }} {{ money(m.credited) }}
            <span v-if="m.pending"> · {{ l('待发','Pending') }} {{ money(m.pending) }}</span>
            <span v-if="m.makeup" class="text-emerald-600"> · {{ l('人工补发','Manual credit') }} +{{ money(m.makeup) }}</span>
          </p>
        </div>
        <details v-if="row.released?.length" class="text-xs text-gray-500">
          <summary class="cursor-pointer">{{ l('未占位订单（最多显示 20 条）','Released orders (up to 20)') }}</summary>
          <p v-for="entry in row.released" :key="entry.order_id" class="mt-2">PAY-{{ entry.order_id }} · #{{ entry.user_id }} · {{ entry.status }} · {{ time(entry.paid_at) }}</p>
        </details>
        <form class="space-y-3" @submit.prevent="save(row)">
          <template v-if="row.state==='open'">
            <div class="grid gap-3 md:grid-cols-2">
              <label>{{ l('成团截止（本地时间）','Deadline (local)') }}
                <input v-model="draft.expires" type="datetime-local" required step="1" :min="local(row.expires)" :max="local(campaign.rules.end)" class="input" />
                <button type="button" class="text-left text-blue-500" @click="extend('expires',60)">+1 {{ l('小时','hour') }}</button>
              </label>
              <label v-if="row.sprint_until">{{ l('翻倍截止（本地时间）','Double deadline (local)') }}
                <input v-model="draft.sprint" required class="input" type="datetime-local" step="1" :min="local(row.sprint_until)" :max="draft.expires" />
                <span class="flex gap-3"><button v-for="n in [15,60,180]" :key="n" class="text-blue-500" type="button" @click="extend('sprint',n)">+{{ n }} {{ l('分钟','min') }}</button></span>
              </label>
            </div>
            <p class="text-xs text-gray-500">{{ l('仅可延长，已过的翻倍时间从当前时间续加。已创建的待付订单仍按原付款期限。','Extensions start from the later of now and the old deadline. Existing checkout deadlines stay unchanged.') }}</p>
            <label>{{ l('广场展示','Visibility') }}
              <select v-model="draft.listing" class="input">
                <option v-for="(text,key) in visibility" :key="key" :value="key" :disabled="key==='public'&&(!campaign.plaza_enabled||!campaign.enabled)">{{ text }}</option>
              </select>
            </label>
          </template>
          <label>{{ l('内部备注','Admin note') }}<input v-model="draft.note" maxlength="200" class="input" /></label>
          <label v-if="row.state==='open'">{{ l('操作原因（提前结束必填）','Reason (required for early closure)') }}<input v-model="draft.reason" maxlength="200" class="input" /></label>
          <p v-if="error" role="alert" class="text-red-500">{{ error }}</p>
          <div class="flex flex-wrap gap-2">
            <button class="btn btn-primary" :disabled="saving">{{ l('保存本团修改','Save this group') }}</button>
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
