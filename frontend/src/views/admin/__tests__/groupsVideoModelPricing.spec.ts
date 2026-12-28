import { describe, expect, it } from 'vitest'

import { hfsyDefaultVideoModels, isHFsyVideoLegacy, isHFsyVideoPerRequest } from '@/constants/hfsyVideoModels'
import {
  createVideoModelPricesForm,
  serializeVideoModelPrices,
  videoModelPriceFamilyRows,
  videoModelPriceResolutions
} from '../groupsVideoModelPricing'

describe('Grok video model pricing form', () => {
  it('keeps compatibility tariffs editable without preselecting them in a new account', () => {
    const listed = hfsyDefaultVideoModels.map(({ id }) => id)
    expect(listed).toHaveLength(32)
    expect(listed).toContain('minimax-h3')
    expect(listed).toContain('sd-2-mini-480')
    const form = createVideoModelPricesForm(undefined, 'video-lt')
    const archived = Object.keys(form).filter(isHFsyVideoLegacy)
    expect(archived).toHaveLength(8)
    for (const model of archived) expect(listed).not.toContain(model)
  })
  it('edits and serializes HFsy 4K and fixed task tariffs', () => {
    const form = createVideoModelPricesForm(undefined, 'video-lt')
    expect(videoModelPriceResolutions('video-lt', 'sd-2.5-4k')).toEqual([{ key: '4k', label: '4K' }])
    expect(videoModelPriceResolutions('video-lt', 'sd-2-vip-1080')).toEqual([{ key: '1080p', label: '1080p' }])
    expect(isHFsyVideoPerRequest('sd-2.5-flash-720-fixed')).toBe(true)
    expect(isHFsyVideoPerRequest('sd-2.5-flash-720')).toBe(false)
    form['sd-2.5-4k']['4k'] = 3.20
    form['sd-2.5-flash-720-fixed']['720p'] = 4.50
    expect(serializeVideoModelPrices(form)).toEqual({
      'sd-2.5-4k': { '4k': 3.20 },
      'sd-2.5-flash-720-fixed': { '720p': 4.50 }
    })
  })
  it('keeps per-second and fixed video-lt variants separate, including NV and 4K', () => {
    const form = createVideoModelPricesForm(undefined, 'video-lt')
    const rates = {
      'happywan-720-fixed-nv': { '720p': 1.2 },
      'happywan-720-nv': { '720p': 0.04 },
      'sd-2.6-flash-720-fixed': { '720p': 0.8 },
      'sd-2.6-flash-720': { '720p': 0.05 },
      'sd-2.6-4k': { '4k': 0.21 },
      'kling-4.5-1080': { '1080p': 0.13 },
      'muse-video-2.0-extend': { '720p': 0.01 },
      'wan-3.0-480': { '480p': 0.08 }
    }
    for (const [id, tariff] of Object.entries(rates)) {
      expect(videoModelPriceResolutions('video-lt', id).map(row => row.key)).toEqual(Object.keys(tariff))
      Object.assign(form[id], tariff)
    }
    expect(serializeVideoModelPrices(form)).toEqual(rates)
    expect(Object.keys(form).filter(isHFsyVideoPerRequest).sort()).toEqual([
      'happywan-1080-fixed-nv', 'happywan-480-fixed-nv', 'happywan-720-fixed-nv',
      'minimax-h3', 'sd-2.5-flash-720-fixed', 'sd-2.6-flash-720-fixed'
    ])
    expect(form).not.toHaveProperty('sd-2.6-720-nv')
  })

  it('keeps Wan standard and prime rates independent with eight decimal places', () => {
    const form = createVideoModelPricesForm({ 'wan-friendly': { '720p': 0.01234567 } }, 'bailian')
    form['wan3.0-video']['1080p'] = 0.02345678
    form['wan3.0-video-prime']['1080p'] = 0.12345678
    expect(videoModelPriceFamilyRows(form, 'bailian').map(({ key }) => key)).toEqual([
      'wan3.0-video', 'wan3.0-video-prime', 'wan-friendly'
    ])
    expect(serializeVideoModelPrices(form)).toEqual({
      'wan-friendly': { '720p': 0.01234567 },
      'wan3.0-video': { '1080p': 0.02345678 },
      'wan3.0-video-prime': { '1080p': 0.12345678 }
    })
  })
  it('provides editable rows for both canonical Grok video families', () => {
    const form = createVideoModelPricesForm()

    expect(videoModelPriceFamilyRows(form).map(({ key }) => key)).toEqual([
      'grok-imagine-video',
      'grok-imagine-video-1.5'
    ])
    expect(form['grok-imagine-video']['480p']).toBeNull()
    expect(form['grok-imagine-video-1.5']['1080p']).toBeNull()
  })

  it('serializes only finite non-negative prices and preserves future families', () => {
    const form = createVideoModelPricesForm({
      'grok-imagine-video-2': { '1080p': 0.4 }
    })
    form['grok-imagine-video']['480p'] = 0.05
    form['grok-imagine-video']['720p'] = ''
    form['grok-imagine-video-1.5']['1080p'] = -1

    expect(serializeVideoModelPrices(form)).toEqual({
      'grok-imagine-video': { '480p': 0.05 },
      'grok-imagine-video-2': { '1080p': 0.4 }
    })
  })

  it('round-trips unknown model families so editing does not discard them', () => {
    const form = createVideoModelPricesForm({
      'grok-imagine-video-2': { '480p': 0.2 }
    })

    expect(videoModelPriceFamilyRows(form).map(({ key }) => key)).toContain(
      'grok-imagine-video-2'
    )
    expect(serializeVideoModelPrices(form)).toMatchObject({
      'grok-imagine-video-2': { '480p': 0.2 }
    })
  })
})
