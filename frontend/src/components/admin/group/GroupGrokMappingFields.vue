<template>
  <section class="mt-4 border-t border-gray-200 pt-4 dark:border-dark-400" data-testid="group-grok-mapping">
    <h4 class="text-sm font-medium text-gray-700 dark:text-gray-300">{{ t('admin.groups.modelMapping.grokTitle') }}</h4>
    <p class="mt-1 text-xs text-gray-500 dark:text-gray-400">{{ t('admin.groups.modelMapping.grokHint') }}</p>
    <div class="mt-3 grid grid-cols-1 gap-3 sm:grid-cols-2">
      <label v-for="source in grokMappingSources(platform)" :key="source" class="text-sm text-gray-600 dark:text-gray-400">
        <span class="font-mono">{{ label(source) }}</span>
        <input
          class="input mt-1"
          :value="rows.find(row => row.grok && row.source === source)?.target"
          placeholder="grok-4.7"
          pattern="[^*]*"
          :aria-label="label(source)"
          @input="update(source, ($event.target as HTMLInputElement).value)"
        />
      </label>
    </div>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { grokMappingSources, type GroupModelMappingRow } from '@/views/admin/groupsModelMapping'

defineProps<{ platform: string }>()
const label = (source: string) => source.replace(/@grok$/, '')
const { t } = useI18n()
const rows = defineModel<GroupModelMappingRow[]>({ required: true })

function update(source: string, target: string) {
  const row = rows.value.find(item => item.grok && item.source === source)
  if (row) row.target = target
  else rows.value.push({ source, target, grok: true })
}
</script>
