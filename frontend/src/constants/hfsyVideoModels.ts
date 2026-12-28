import { videoLTAdminModels } from './hfsyVideoModels.generated'

interface HFsyVideoModel {
  id: string
  resolution: '480p' | '720p' | '1080p' | '4k'
  perRequest?: boolean
  legacy?: boolean
}

export const hfsyVideoModels: readonly HFsyVideoModel[] = videoLTAdminModels

// Keep archived IDs editable for existing mappings, but omit them when
// seeding a new account. The gateway applies its own discovery filter.
export const hfsyDefaultVideoModels = hfsyVideoModels.filter(model => !model.legacy)

export function isHFsyVideoLegacy(model: string): boolean {
  return hfsyVideoModels.some(({ id, legacy }) => id === model && legacy)
}

export function isHFsyVideoPerRequest(model: string | null | undefined): boolean {
  return hfsyVideoModels.some(({ id, perRequest }) => id === model && perRequest)
}
