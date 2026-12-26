<template>
  <section class="card" data-testid="claude56-thinking">
    <div class="border-b border-gray-100 px-6 py-4 dark:border-dark-700">
      <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
        {{ t('admin.settings.claude56Thinking.title') }}
      </h2>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        {{ t('admin.settings.claude56Thinking.description') }}
      </p>
    </div>
    <div class="space-y-5 p-6">
      <p v-if="loading" class="text-sm text-gray-500">{{ t('common.loading') }}</p>
      <div v-else-if="!form" class="flex items-center justify-between gap-4">
        <p role="alert">{{ t('admin.settings.claude56Thinking.loadFailed') }}</p>
        <button type="button" class="btn btn-secondary btn-sm" @click="load">
          {{ t('admin.settings.claude56Thinking.retry') }}
        </button>
      </div>
      <template v-else>
        <div v-for="option in options" :key="option.key" class="flex items-center justify-between gap-4">
          <div>
            <p class="text-sm font-medium text-gray-900 dark:text-white">{{ t(option.label) }}</p>
            <p :id="option.key + '-hint'" class="mt-1 text-sm text-gray-500 dark:text-gray-400">
              {{ t(option.hint) }}
            </p>
          </div>
          <Toggle
            v-model="form[option.key]"
            :data-testid="option.key"
            :aria-label="t(option.label)"
            :aria-describedby="option.key + '-hint'"
            :disabled="saving"
          />
        </div>
        <div class="flex justify-end border-t border-gray-100 pt-4 dark:border-dark-700">
          <button type="button" class="btn btn-primary btn-sm" :disabled="saving" @click="save">
            {{ saving ? t('common.saving') : t('common.save') }}
          </button>
        </div>
      </template>
    </div>
  </section>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { adminAPI } from '@/api'
import type { Claude56ThinkingSettings } from '@/api/admin/settings'
import Toggle from '@/components/common/Toggle.vue'
import { useAppStore } from '@/stores'
import { extractApiErrorMessage } from '@/utils/apiError'

const { t } = useI18n()
const appStore = useAppStore()
const options = [
  {
    key: 'convert_disabled',
    label: 'admin.settings.claude56Thinking.convertDisabled',
    hint: 'admin.settings.claude56Thinking.convertDisabledHint'
  },
  {
    key: 'repair_display',
    label: 'admin.settings.claude56Thinking.repairDisplay',
    hint: 'admin.settings.claude56Thinking.repairDisplayHint'
  }
] as const
const form = ref<Claude56ThinkingSettings | null>(null)
const loading = ref(true)
const saving = ref(false)

async function load() {
  loading.value = true
  try {
    form.value = await adminAPI.settings.getClaude56ThinkingSettings()
  } catch {
    form.value = null
  } finally {
    loading.value = false
  }
}

async function save() {
  if (!form.value || saving.value) return
  saving.value = true
  try {
    form.value = await adminAPI.settings.updateClaude56ThinkingSettings({ ...form.value })
    appStore.showSuccess(t('admin.settings.claude56Thinking.saved'))
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('admin.settings.claude56Thinking.saveFailed')))
  } finally {
    saving.value = false
  }
}

onMounted(load)
</script>
