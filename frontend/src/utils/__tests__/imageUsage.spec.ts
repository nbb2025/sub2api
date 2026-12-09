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
