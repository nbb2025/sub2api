import { describe, expect, it } from 'vitest'

import { formatImageBillingSize, formatImageSizeBreakdown } from '@/utils/imageUsage'

const imageUsage = {
  image_input_size: null,
  image_output_size: null,
  image_size_source: null,
  image_size_breakdown: null,
}

describe('image usage sizes', () => {
  it.each(['512', '8K'])('displays %s as a billing tier', (tier) => {
    expect(formatImageBillingSize({ ...imageUsage, image_size: tier }, (key) => key)).toBe(tier)
  })

  it('displays all breakdown tiers in ascending order', () => {
    expect(formatImageSizeBreakdown({
      ...imageUsage,
      image_size: '8K',
      image_size_breakdown: { '8K': 2, '4K': 1, '512': 3, '2K': 1, '1K': 2 },
    })).toBe('512 x 3, 1K x 2, 2K x 1, 4K x 1, 8K x 2')
  })
})

const t = (key: string) => key

describe('imageUsage 8K tier formatting', () => {
  it('recognizes 512, 1K, 2K, 4K, 8K, and mixed as standard billing sizes', () => {
    for (const tier of ['512', '1K', '2K', '4K', '8K', 'mixed']) {
      expect(formatImageBillingSize({ ...imageUsage, image_size: tier }, t)).toBe(tier)
    }
    expect(formatImageBillingSize({ ...imageUsage, image_size: 'custom' }, t)).toBe(
      'usage.imageSizeLegacyUnstandardized: custom'
    )
    expect(formatImageBillingSize({ ...imageUsage, image_size: null }, t)).toBe('usage.imageSizeNotRecorded')
  })

  it('includes 8K counts in image size breakdowns', () => {
    expect(formatImageSizeBreakdown({ ...imageUsage, image_size: null, image_size_breakdown: { '8K': 2 } })).toBe(
      '8K x 2'
    )
    expect(formatImageSizeBreakdown({ ...imageUsage, image_size: null, image_size_breakdown: { '4K': 1, '8K': 2 } })).toBe(
      '4K x 1, 8K x 2'
    )
  })
})
