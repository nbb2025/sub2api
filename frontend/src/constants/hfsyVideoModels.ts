interface HFsyVideoModel {
  id: string
  resolution: '480p' | '720p' | '1080p' | '4k'
  perRequest?: boolean
}

export const hfsyVideoModels: readonly HFsyVideoModel[] = [
  { id: 'wan-3.0-480', resolution: '480p' },
  { id: 'wan-3.0-720', resolution: '720p' },
  { id: 'happywan-480', resolution: '480p' },
  { id: 'happywan-720', resolution: '720p' },
  { id: 'happywan-1080', resolution: '1080p' },
  { id: 'happywan-480-nv', resolution: '480p' },
  { id: 'happywan-720-nv', resolution: '720p' },
  { id: 'happywan-1080-nv', resolution: '1080p' },
  { id: 'happywan-480-fixed-nv', resolution: '480p', perRequest: true },
  { id: 'happywan-720-fixed-nv', resolution: '720p', perRequest: true },
  { id: 'happywan-1080-fixed-nv', resolution: '1080p', perRequest: true },
  { id: 'muse-video-2.0', resolution: '720p' },
  { id: 'muse-video-2.0-edit', resolution: '720p' },
  { id: 'muse-video-2.0-extend', resolution: '720p' },
  { id: 'kling-4.5-480', resolution: '480p' },
  { id: 'kling-4.5-1080', resolution: '1080p' },
  { id: 'sd-2.6-flash-480', resolution: '480p' },
  { id: 'sd-2.6-flash-720', resolution: '720p' },
  { id: 'sd-2.6-flash-720-fixed', resolution: '720p', perRequest: true },
  { id: 'sd-2.6-flash-1080', resolution: '1080p' },
  { id: 'sd-2.6-720', resolution: '720p' },
  { id: 'sd-2.6-1080', resolution: '1080p' },
  { id: 'sd-2.6-4k', resolution: '4k' },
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
