<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { apiClient } from '@/api/client'

const props = defineProps<{ campaign: number }>()
interface Row {
  user_id: number
  email: string
  title: string
  order_id: number
  slot: number
  cents: number
  time: string
  credited: boolean
  credited_at?: string
  recharge_code?: string
  out_trade_no?: string
  makeup?: number
  makeup_at?: string
  makeup_conflict?: boolean
  revealed: boolean
}
const { locale } = useI18n()
const l = (zh: string, en: string) => locale.value.startsWith('zh') ? zh : en
const dollars = (n: number) => '$' + (n / 100).toFixed(2)
const draft = ref('')
const query = ref('')
const rows = ref<Row[]>([])
const cursor = ref('')
const error = ref(false)
const loading = ref(false)
let request: AbortController | undefined

async function load(more = false) {
  request?.abort()
  const current = new AbortController()
  request = current
  if (!more) {
    query.value = draft.value.trim()
    rows.value = []
    cursor.value = ''
  }
  loading.value = true
  error.value = false
  try {
    const { data } = await apiClient.get<{ items: Row[]; next_cursor?: string }>(
      '/admin/payment/campaigns/' + props.campaign + '/rewards',
      { params: { q: query.value, cursor: cursor.value }, signal: current.signal }
    )
    if (current.signal.aborted) return
    rows.value = rows.value.concat(data.items)
    cursor.value = data.next_cursor || ''
  } catch {
    if (!current.signal.aborted) error.value = true
  } finally {
    if (!current.signal.aborted) loading.value = false
  }
}
onMounted(() => void load())
onBeforeUnmount(() => request?.abort())
</script>

<template>
  <section class="w-full min-w-0 rounded-xl border border-gray-200 p-4 dark:border-dark-600" :aria-label="l('赠送记录','Reward history')">
    <form class="flex flex-wrap items-center gap-2" @submit.prevent="load()">
      <input v-model="draft" type="search" maxlength="256" class="input min-w-0 basis-full sm:flex-1"
        :aria-label="l('搜索赠送记录','Find rewards')" :placeholder="l('邮箱、#用户 ID 或订单号','Email, #user ID or order number')" />
      <button class="btn btn-secondary" :disabled="loading">{{ l('查询','Search') }}</button>
      <button v-if="query || draft" type="button" class="btn btn-secondary" @click="draft='';load()">{{ l('重置','Reset') }}</button>
    </form>
    <p class="mt-2 text-xs text-gray-600 dark:text-gray-300">{{ l('也可输入完整的商户单号或充值码。','You can also enter a full merchant order number or recharge code.') }}</p>
    <ul class="mt-3 divide-y divide-gray-200 text-sm dark:divide-dark-600">
      <li v-for="r in rows" :key="r.order_id + ':' + r.slot" class="grid gap-2 py-3 md:grid-cols-3">
        <div class="min-w-0 break-all">
          <b>{{ r.email }} · #{{ r.user_id }}</b>
          <div class="text-gray-600 dark:text-gray-300">{{ l('订单','Order') }} #{{ r.order_id }} {{ r.recharge_code || r.out_trade_no }}</div>
        </div>
        <div class="min-w-0 break-words">
          <div class="font-medium">{{ r.title }}</div>
          {{ r.slot > 0 ? l('抽奖第 ' + r.slot + ' 张','Draw #' + r.slot) : r.slot === -1 ? l('团长专属抽奖','Host draw') : l('成团赠金','Group bonus') }}
          <span v-if="r.slot > 0" class="text-gray-600 dark:text-gray-300"> · {{ r.revealed ? l('已查看','Viewed') : l('未查看','Unseen') }}</span>
          <div class="text-gray-600 dark:text-gray-300">{{ new Date(r.time).toLocaleString() }}</div>
        </div>
        <div class="min-w-0 break-words md:text-right">
          <strong class="tabular-nums" :class="r.cents && r.credited ? 'text-emerald-700 dark:text-emerald-400' : ''">{{ r.cents ? '+' + dollars(r.cents + (r.makeup ?? 0)) : l('未中奖','No prize') }}</strong>
          <span v-if="r.cents"> · {{ r.credited ? l('已到账','Credited') : l('到账中','Processing') }}</span>
          <div v-if="r.cents && r.credited_at" class="text-gray-600 dark:text-gray-300">{{ new Date(r.credited_at).toLocaleString() }}</div>
          <div v-if="r.makeup && r.makeup_at">{{ l('成团赠金','Group bonus') }} +{{ dollars(r.cents) }} · {{ l('人工补发','Manual credit') }} +{{ dollars(r.makeup) }} · {{ new Date(r.makeup_at).toLocaleString() }}</div>
          <div v-if="r.makeup_conflict" class="text-amber-600">{{ l('补发记录待核实','Manual credit requires review') }}</div>
        </div>
      </li>
    </ul>
    <div class="mt-2 text-sm text-gray-600 dark:text-gray-300" role="status">
      <span v-if="error">{{ l('读取失败，请重试。','Could not load records. Please retry.') }}</span>
      <span v-else-if="loading">{{ l('正在查询…','Loading…') }}</span>
      <span v-else-if="!rows.length">{{ l('没有匹配的赠送记录','No matching rewards') }}</span>
      <button v-if="cursor" class="btn btn-secondary" :disabled="loading" @click="load(true)">{{ l('加载更早记录','Load older records') }}</button>
    </div>
  </section>
</template>
