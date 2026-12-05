interface HFsyVideoModel {
  id: string
  resolution: '480p' | '720p' | '1080p' | '4k'
  perRequest?: boolean
}

export const hfsyVideoModels: readonly HFsyVideoModel[] = [
  { id: 'sd-2.5-480', resolution: '480p' },
  { id: 'sd-2.5-720', resolution: '720p' },
  { id: 'sd-2.5-1080', resolution: '1080p' },
  { id: 'sd-2.5-4k', resolution: '4k' },
  { id: 'sd-2.5-flash-480', resolution: '480p' },
  { id: 'sd-2.5-flash-720', resolution: '720p' },
  { id: 'sd-2.5-flash-720-fixed', resolution: '720p', perRequest: true },
  { id: 'sd-2-fast-480', resolution: '480p' },
  { id: 'sd-2-fast-720', resolution: '720p' },
  { id: 'sd-2-mini-480', resolution: '480p' },
  { id: 'sd-2-mini-720', resolution: '720p' },
  { id: 'sd-2-vip', resolution: '480p' },
  { id: 'sd-2-vip-480', resolution: '480p' },
  { id: 'sd-2-vip-720', resolution: '720p' },
  { id: 'sd-2-vip-1080', resolution: '1080p' },
  { id: 'sd-2-vip-4k', resolution: '4k' },
  { id: 'minimax-h3', resolution: '720p', perRequest: true },
]

export function isHFsyVideoPerRequest(model: string | null | undefined): boolean {
  return hfsyVideoModels.some(({ id, perRequest }) => id === model && perRequest)
}
