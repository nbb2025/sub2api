<template>
  <BaseDialog
    :show="true"
    :title="t('admin.accounts.copyOAuth.title')"
    :close-on-escape="!busy"
    :show-close-button="!busy"
    @close="!busy && emit('close')"
  >
    <div class="space-y-4 text-sm">
      <div class="space-y-1 rounded-lg bg-gray-50 p-3 dark:bg-dark-700">
        <div class="flex items-center justify-between gap-2 text-xs text-gray-500 dark:text-dark-300">
          <span>{{ t('admin.accounts.copyOAuth.source') }} #{{ account.id }}</span>
          <span class="font-medium">{{ platformLabel(account.platform) }} · OAuth</span>
        </div>
        <p class="break-all font-semibold text-gray-900 dark:text-white">{{ account.name }}</p>
        <p class="text-gray-600 dark:text-dark-200">
          {{ t('admin.accounts.copyOAuth.summary', {
            concurrency: account.concurrency, priority: account.priority, rate: account.rate_multiplier ?? 1
          }) }}
        </p>
        <p class="truncate text-xs text-gray-500 dark:text-dark-300" :title="groupNames">
          {{ t('admin.accounts.columns.groups') }} · {{ groupNames }}
        </p>
        <p class="truncate text-xs text-gray-500 dark:text-dark-300" :title="proxyName">
          {{ t('admin.accounts.proxy') }} · {{ proxyName }}
        </p>
        <p v-if="account.expires_at" class="text-xs text-gray-500 dark:text-dark-300">
          {{ t('admin.accounts.expiresAt') }} · {{ formatDateTimeToMinute(new Date(account.expires_at * 1000)) }}
        </p>
        <p v-if="disabledSource || !account.schedulable" class="text-amber-600 dark:text-amber-400">
          {{ t(disabledSource ? 'admin.accounts.copyOAuth.inactive' : 'admin.accounts.copyOAuth.paused') }}
        </p>
      </div>
      <p class="text-gray-600 dark:text-dark-300">{{ t('admin.accounts.copyOAuth.hint') }}</p>

      <div>
        <div class="mb-1.5 flex items-center justify-between">
          <label for="copy-oauth-tokens" class="font-medium text-gray-800 dark:text-dark-100">Refresh Token</label>
          <button
            type="button"
            class="flex items-center gap-1 text-xs text-gray-500 hover:text-primary-600 dark:text-dark-300"
            :aria-pressed="reveal"
            :disabled="busy"
            @click="reveal = !reveal"
          >
            <Icon :name="reveal ? 'eyeOff' : 'eye'" size="sm" />
            {{ t(reveal ? 'admin.accounts.copyOAuth.hide' : 'admin.accounts.copyOAuth.show') }}
          </button>
        </div>
        <textarea
          id="copy-oauth-tokens"
          v-model="input"
          rows="5"
          wrap="off"
          class="input w-full resize-y font-mono text-sm"
          :class="{ masked: !reveal && input }"
          :placeholder="t('admin.accounts.copyOAuth.placeholder')"
          :disabled="busy"
          autocomplete="off"
          autocapitalize="off"
          autocorrect="off"
          spellcheck="false"
          @input="report = null"
        />
        <div v-if="busy" class="mt-2 space-y-1" role="status">
          <p>{{ t('admin.accounts.copyOAuth.progress', { done, total: batch.rows.length }) }}</p>
          <progress class="h-1.5 w-full accent-primary-500" :value="done" :max="batch.rows.length" />
        </div>
        <div v-else class="mt-1 flex flex-wrap justify-between gap-1 text-xs text-gray-500 dark:text-dark-300">
          <span>{{ t('admin.accounts.copyOAuth.count', { count: batch.rows.length }) }}</span>
          <span v-if="batch.duplicates">{{ t('admin.accounts.copyOAuth.duplicates', { count: batch.duplicates }) }}</span>
        </div>
      </div>

      <div v-if="report" role="status" class="space-y-1 text-sm">
        <p class="font-medium">{{ t('admin.accounts.copyOAuth.result', report.totals) }}</p>
        <p class="text-xs text-gray-500 dark:text-dark-300">{{ t('admin.accounts.copyOAuth.retryHint') }}</p>
        <ul class="max-h-32 space-y-1 overflow-y-auto text-xs text-red-600 dark:text-red-400">
          <li v-for="item in report.errors" :key="item.line">
            {{ t('admin.accounts.copyOAuth.row', { line: item.line }) }} · {{ item.message }}
          </li>
        </ul>
      </div>
    </div>

    <template #footer>
      <div class="flex justify-end gap-2">
        <button v-if="busy" type="button" class="btn btn-secondary" :disabled="stopping" @click="stopping = true">
          {{ t(stopping ? 'admin.accounts.copyOAuth.stopping' : 'admin.accounts.copyOAuth.stop') }}
        </button>
        <template v-else>
          <button type="button" class="btn btn-secondary" @click="emit('close')">{{ t('common.close') }}</button>
          <button type="button" class="btn btn-primary" :disabled="!batch.rows.length" @click="submit">
            {{ t('admin.accounts.copyOAuth.submit') }}
          </button>
        </template>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api/admin'
import BaseDialog from '@/components/common/BaseDialog.vue'
import { Icon } from '@/components/icons'
import { useAppStore } from '@/stores/app'
import type { Account, Group } from '@/types'
import { formatDateTimeToMinute } from '@/utils/format'
import { platformLabel } from '@/utils/platformColors'

const props = defineProps<{ account: Account; groups?: Pick<Group, 'id' | 'name'>[] }>()
const emit = defineEmits<{ close: []; created: [] }>()
const { t } = useI18n()
const appStore = useAppStore()
const groupNames = computed(() => {
  const names = new Map(props.groups?.map(group => [group.id, group.name]))
  return props.account.group_ids?.map(id => names.get(id) || `#${id}`).join(' / ') ||
    t('admin.accounts.schedulerScore.ungrouped')
})
const proxyName = computed(() => {
  const source = props.account
  if (source.proxy_fallback_origin_id) return source.proxy_fallback_origin_name || `#${source.proxy_fallback_origin_id}`
  return source.proxy_id ? source.proxy?.name || `#${source.proxy_id}` : t('admin.accounts.noProxy')
})
const disabledSource = computed(() => ['inactive', 'disabled'].includes(props.account.status))
const input = ref('')
const reveal = ref(false)
const busy = ref(false)
const stopping = ref(false)
const done = ref(0)
type RowError = { line: number; message: string }
const report = ref<{
  totals: { success: number; failed: number; pending: number }
  errors: RowError[]
} | null>(null)

const batch = computed(() => {
  const seen = new Set<string>()
  const rows: { line: number; rt: string }[] = []
  let duplicates = 0
  input.value.split(/\r\n?|\n/).forEach((value, index) => {
    const rt = value.trim()
    if (!rt) return
    if (seen.has(rt)) {
      duplicates++
      return
    }
    seen.add(rt)
    rows.push({ line: index + 1, rt })
  })
  return { rows, duplicates }
})

// Never display or log a raw request error, which could contain a token.
function failureMessage(error: unknown) {
  const reason = (error as { reason?: string } | null)?.reason
  switch (reason) {
    case 'OAUTH_COPY_RT_IN_USE':
    case 'IDEMPOTENCY_KEY_CONFLICT': return t('admin.accounts.copyOAuth.inUse')
    case 'OAUTH_COPY_INVALID_RT': return t('admin.accounts.copyOAuth.invalid')
    case 'OAUTH_COPY_EXCHANGE_FAILED': return t('admin.accounts.copyOAuth.exchange')
    case 'OAUTH_COPY_UNSUPPORTED': return t('admin.accounts.copyOAuth.unsupported')
    case 'OAUTH_COPY_PROXY_UNAVAILABLE': return t('admin.accounts.copyOAuth.proxy')
    case 'IDEMPOTENCY_IN_PROGRESS':
    case 'IDEMPOTENCY_RETRY_BACKOFF': return t('admin.accounts.copyOAuth.busy')
    case 'OAUTH_COPY_SAVE_FAILED': return t('admin.accounts.copyOAuth.save')
    default: return t('admin.accounts.copyOAuth.failed')
  }
}

let unmounted = false
onBeforeUnmount(() => {
  unmounted = true
  input.value = ''
})

async function submit() {
  const { rows } = batch.value
  if (busy.value || !rows.length) return
  const sourceID = props.account.id
  const remaining: string[] = []
  const errors: RowError[] = []
  busy.value = true
  stopping.value = false
  reveal.value = false
  report.value = null
  done.value = 0
  try {
    for (const row of rows) {
      if (unmounted || stopping.value) break
      try {
        await adminAPI.accounts.copyOAuth(sourceID, row.rt)
      } catch (error) {
        remaining.push(row.rt)
        errors.push({ line: row.line, message: failureMessage(error) })
      }
      done.value++
    }
    if (unmounted) return
    const success = done.value - errors.length
    const pending = rows.length - done.value
    if (success) emit('created')
    input.value = remaining.concat(rows.slice(done.value).map(row => row.rt)).join('\n')
    if (input.value) {
      report.value = { totals: { success, failed: errors.length, pending }, errors }
    } else {
      appStore.showSuccess(t('admin.accounts.copyOAuth.success', { count: success }))
      emit('close')
    }
  } finally {
    busy.value = false
  }
}
</script>

<style scoped>
.masked {
  -webkit-text-security: disc;
}
</style>
